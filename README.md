# fmpm — FlmpLinux Transactional Package Manager

纯 Go 静态单二进制的 Linux 包管理器，只使用 **v1 `.flp` 格式** 和 **v1 仓库索引**。

## 核心特性
- **SQLite WAL 单表**：`packages.db` 只保存已安装软件包基本信息和状态（`installed` / `config-files`）；文件清单、钩子、受保护列表存入 `/var/lib/fmpm/info/`，事务历史写入 `history.log`。
- **6 阶段原子事务**：`flock` 互斥锁 + 同目录暂存 `.fmpm-new.<txid>` + 原子 `rename` + `journal.json` 崩溃恢复。所有写命令（安装、删除、升级、更新索引等）全程持有同一把写锁，第二个写命令会阻塞等待；查询命令不加锁。
- **v1 `.flp`**：`package.json` + `data.tar.{zst,xz,bz2,gz}` + 8 个生命周期钩子 + `trigger` 触发器脚本 + `prevent_file`。
- **v1 仓库**：`/etc/fmpm/sources.list` + 根目录 `metadata`（JSON + OpenPGP 签名）+ `packages/<源>/<架构>/Packages.xz`，按 metadata 中的 SHA-256 增量下载。
- **文件级审计**：`history.log` 记录每个事务以及被释放、删除或保留的文件路径、动作、状态和 SHA-256。
- **配置保护**：升级时对 `backup`/`prevent_file` 文件三方合并，冲突写入 `.fmnew`。
- **lifetime hooks**：支持 v1 的 pre/post install/remove/purge/upgrade 钩子；非 root 的 `--root` 模式下不执行钩子。
- **新增命令**：`download`、`reinstall`、`clean`、`verify`、`show`、`check`、`purge`。
- **进度条**：`update`/`install`/`upgrade`/`download`/`remove`/`purge` 等操作在终端显示下载和事务阶段进度；可用 `FMPM_PROGRESS=1` 强制开启。
- **事务期间忽略中断**：安装/删除软件包的事务期间会忽略 `SIGINT`、`SIGTERM`、`SIGHUP`、`SIGQUIT`（`^C`、`kill` 等），事务开始前和下载软件包/索引阶段仍可正常取消；`SIGKILL` 无法捕获。
- **list 状态视图**：合并已安装包和仓库索引，列出所有包的 `已安装`、`未安装`、`配置文件残留`、手动/自动、固定状态。
- **C ABI 与 Go SDK**：`capi/` 导出 `libfmpm.so`，`pkg/fmpm` 提供纯 Go 客户端。
- **声明式触发器**：`triggers/*.toml` 支持路径匹配和安装/升级/卸载事件。
- **包级触发器**：`.flp` 可在 `package.json` 的 `triggers` 中声明路径触发器或手动触发器，由包根目录的 `trigger` 脚本处理；`fmpm trigger-run` 可手动触发。

## `.flp` 格式

完整说明见 [flp_file.md](./flp_file.md)，`package.json` 字段与依赖约束见
[package_json.md](./package_json.md)。

v1 归档是一个 tar（可带外层压缩，按魔数识别），根目录包含：

- `package.json`（`meta_version: 1`，字段：`name`、`version`、`architecture`、`description`、`license`/`licence`、`dependencies`、`breaks`/`break`、`builder`、`homepage`）
- `data.tar.zst` / `data.tar.xz` / `data.tar.bz2` / `data.tar.gz`（优先级：`zst → xz → bz2 → gz`，只使用优先级最高的一个负载）。系统存在 `xz` 命令时会自动用它加速 xz 解压，设置 `FMPM_XZ=0` 可强制使用纯 Go 解码器。
- 可选钩子：`pre_install`、`post_install`、`pre_remove`、`post_remove`、`pre_purge`、`post_purge`、`pre_upgrade`、`post_upgrade`
- 可选 `trigger` 触发器脚本；`package.json` 的 `triggers` 数组声明以 `/` 开头的路径触发器和手动触发器
- 可选 `prevent_file`（JSON 数组、JSON 字符串或逐行文本）

`prevent_file` 会与包实际释放的文件列表求交集后写入 `<name>:<arch>.conffiles`；不属于该包的文件不会进入 protected 列表。

### 包状态与卸载语义

- 安装完成后状态为 `installed`。
- `remove` 会删除包释放的文件并清理空目录；如果存在 `pre_purge`/`post_purge` 钩子，或存在非空的 `prevent_file` 交集，则包记录转为 `config-files`，受保护文件保留。
- `config-files` 状态的包不能再用 `remove` 删除，必须使用 `purge`。
- `purge` 对已安装包先执行一次 `remove`（可能进入 `config-files`），然后执行第二次 purge 事务删除残余文件、空目录和包记录；对已经是 `config-files` 的包直接执行 purge。

## 文件布局

```text
/var/lib/fmpm/
├── packages.db                 # 只保存 packages 表
├── info/
│   ├── <name>:<arch>.list      # 释放文件，一行一个相对路径
│   ├── <name>:<arch>.conffiles # 受保护文件，一行一个绝对路径
│   ├── <name>:<arch>.sha256s   # <sha256>  <相对路径>
│   └── <name>:<arch>.<hook>    # 生命周期钩子与 trigger 脚本，0755
├── lists/
│   ├── <repo>.json             # 已同步的 v1 仓库解析索引
│   └── <repo>/<arch>/Packages.xz # 本地原始索引，用于哈希比较
├── history.log                 # JSON Lines：事务、包变更、文件审计
├── pending_triggers            # 待执行触发器，一行一个
├── fmpm.lock
└── journal.json                # 仅事务进行中存在
```

`packages.db` 中只有 `packages` 表；仓库索引、事务历史、触发器队列、文件清单和钩子都不再放在数据库中。

## 仓库配置

编辑 `/etc/fmpm/sources.list`：

```text
# <base-url> <source-name>
https://example.com/flmp/ main
```

仓库根目录 `<base-url>/` 需要提供 `metadata` 文件和 `packages/` 目录：

```text
<base-url>/metadata
<base-url>/packages/<source-name>/<arch>/Packages.xz
```

`metadata` 的前面是 JSON，尾部是前面 JSON 的 OpenPGP 签名：

```json
{"repos":{"main":["x86_64"]},"sha256s":{"packages/main/x86_64/Packages.xz":"<sha256>"}}
```

`update` 流程：

1. 下载 `<base-url>/metadata`；
2. 用尾部签名验证前面的 JSON；
3. 按当前源名读取 `repos["<源名>"]`，检查本机配置的架构是否在该列表中；
4. 对该架构检查本地 `Packages.xz` 的 SHA-256 是否与 `sha256s` 中的值一致；
5. 一致则跳过下载，不一致则下载 `Packages.xz` 并再次校验 SHA-256；
6. 解析索引并写入 `/var/lib/fmpm/lists/<repo>/<arch>/Packages.xz` 和 `<repo>.json`。

公钥放在 `/etc/fmpm/keyrings/`。架构列表读取 `/var/lib/fmpm/architectures`（缺失时默认 `x86_64`）。

## 常用命令

```text
fmpm update                  # 更新 v1 仓库索引
fmpm install <pkg>           # 安装
fmpm download <pkg>          # 只下载不安装
fmpm install-local <pkg.flp> # 安装本地 v1 包
fmpm upgrade                 # 升级
fmpm reinstall <pkg>         # 重装已安装版本
fmpm remove <pkg>            # 卸载（可能进入 config-files 状态）
fmpm purge <pkg>             # 彻底删除残余配置
fmpm autoremove              # 清理孤儿依赖
fmpm list                    # 列出所有软件包及状态（已安装/未安装/配置文件残留等）
fmpm show <pkg>              # 显示详细信息
fmpm verify                  # 校验已安装文件与 SHA-256
fmpm check                   # 检查依赖/冲突一致性
fmpm clean                   # 清理下载缓存
fmpm hold / unhold          # 锁定/解锁版本
fmpm owns <path>             # 查询文件归属
fmpm trigger-run <name>      # 按名称手动运行已安装包的 trigger 脚本
fmpm history                 # 事务历史
```

## 构建与测试

```bash
make build       # 纯 Go 静态编译 build/fmpm
make test        # go test ./...
make test-capi   # 构建并测试 C ABI
```

依赖：Go 1.21+，模块 `github.com/flmpst/libsolver` 以及私有 `libsolver` 源码；本地构建时 `go.mod` 通过 `replace` 指向 `../libsolver`。

## 许可证

GPLv3
