package main

import (
	"github.com/flmpst/fmpm/internal/downloader"
	"github.com/flmpst/fmpm/internal/progress"
)

func newTxProgress(title string) (*progress.Bar, func(int, int, string)) {
	bar := progress.New(title, 5)
	return bar, func(step, total int, label string) {
		bar.Update(int64(step), label)
	}
}

func newDownloadProgress(title string, items []downloader.Item) (*progress.Bar, func(int64, int64)) {
	var total int64
	for _, it := range items {
		if it.Size > 0 {
			total += it.Size
		}
	}
	bar := progress.New(title, total)
	return bar, func(done, _ int64) {
		bar.Set(done)
	}
}
