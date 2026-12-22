package downloader

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

type Item struct {
	Name     string
	Filename string   // basename saved in cacheDir
	URLs     []string // candidate mirror URLs (failover order)
	SHA256   string   // mandatory expected SHA256
	Size     int64    // optional expected size, used for progress reporting
}

type Downloader struct {
	CacheDir    string
	Concurrency int
	Timeout     time.Duration
	// Progress is called with (downloadedBytes, totalBytes). It is called from
	// download goroutines and must be safe for concurrent use.
	Progress func(done, total int64)
}

func New(cacheDir string, concurrency, timeoutSec int) *Downloader {
	if concurrency <= 0 {
		concurrency = 4
	}
	if timeoutSec <= 0 {
		timeoutSec = 30
	}
	return &Downloader{
		CacheDir:    cacheDir,
		Concurrency: concurrency,
		Timeout:     time.Duration(timeoutSec) * time.Second,
	}
}

// DownloadAll concurrently downloads all missing items into CacheDir with multi-mirror failover
// and mandatory SHA256 verification. Returns local paths in the same order as items.
func (d *Downloader) DownloadAll(items []Item) ([]string, error) {
	if err := os.MkdirAll(d.CacheDir, 0755); err != nil {
		return nil, err
	}
	paths := make([]string, len(items))
	if len(items) == 0 {
		return paths, nil
	}

	client := &http.Client{Timeout: d.Timeout}
	sem := make(chan struct{}, d.Concurrency)
	var wg sync.WaitGroup
	var mu sync.Mutex
	var firstErr error
	var totalBytes int64
	var doneBytes int64
	for _, it := range items {
		if it.Size > 0 {
			totalBytes += it.Size
		}
	}
	report := func() {
		if d.Progress != nil {
			d.Progress(atomic.LoadInt64(&doneBytes), totalBytes)
		}
	}
	report()

	for i, item := range items {
		wg.Add(1)
		go func(idx int, it Item) {
			defer wg.Done()
			sem <- struct{}{}
			defer func() { <-sem }()

			dest := filepath.Join(d.CacheDir, it.Filename)
			if err := verifyFileSHA256(dest, it.SHA256); err == nil {
				paths[idx] = dest
				if it.Size > 0 {
					atomic.AddInt64(&doneBytes, it.Size)
					report()
				}
				return
			}

			var lastErr error
			for _, u := range it.URLs {
				if err := downloadOne(client, u, dest, it.SHA256, func(n int64) {
					atomic.AddInt64(&doneBytes, n)
					report()
				}); err == nil {
					paths[idx] = dest
					return
				} else {
					lastErr = err
				}
			}

			mu.Lock()
			if firstErr == nil {
				firstErr = fmt.Errorf("download %s failed: %w", it.Name, lastErr)
			}
			mu.Unlock()
		}(i, item)
	}
	wg.Wait()
	if firstErr != nil {
		return nil, firstErr
	}
	return paths, nil
}

type progressReader struct {
	r  io.Reader
	on func(int64)
}

func (p progressReader) Read(buf []byte) (int, error) {
	n, err := p.r.Read(buf)
	if n > 0 && p.on != nil {
		p.on(int64(n))
	}
	return n, err
}

func downloadOne(client *http.Client, url, dest, wantSHA string, onBytes func(int64)) error {
	resp, err := client.Get(url)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fmt.Errorf("HTTP %d from %s", resp.StatusCode, url)
	}

	tmp := dest + ".part"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	h := sha256.New()
	body := io.Reader(resp.Body)
	if onBytes != nil {
		body = progressReader{r: body, on: onBytes}
	}
	if _, err := io.Copy(io.MultiWriter(f, h), body); err != nil {
		f.Close()
		_ = os.Remove(tmp)
		return err
	}
	if err := f.Close(); err != nil {
		_ = os.Remove(tmp)
		return err
	}

	got := hex.EncodeToString(h.Sum(nil))
	if wantSHA != "" && got != strings.ToLower(strings.TrimSpace(wantSHA)) {
		_ = os.Remove(tmp)
		return fmt.Errorf("sha256 mismatch for %s: got %s, want %s", filepath.Base(dest), got, wantSHA)
	}
	return os.Rename(tmp, dest)
}

func verifyFileSHA256(path, wantSHA string) error {
	f, err := os.Open(path)
	if err != nil {
		return err
	}
	defer f.Close()
	if wantSHA == "" {
		return nil
	}
	h := sha256.New()
	if _, err := io.Copy(h, f); err != nil {
		return err
	}
	got := hex.EncodeToString(h.Sum(nil))
	if got != strings.ToLower(strings.TrimSpace(wantSHA)) {
		return fmt.Errorf("sha256 mismatch")
	}
	return nil
}
