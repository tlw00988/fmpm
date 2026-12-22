# `.flp` 软件包格式

`.flp` 是 fmpm 的 v1 软件包格式。一个 `.flp` 文件本质上是一个 tar 归档，
根目录放置元数据、负载归档、可选的生命周期钩子和触发器脚本，以及 `prevent_file`。
外层 tar 可以再经过压缩：读取时按文件魔数识别，支持 tar、gzip、zstd 和 xz
（与文件扩展名无关）。`data.tar.*` 的选择则依据归档内的成员名。

安装本地包可使用 `fmpm install-local demo_1.0.0.flp`。

## 归档结构

```text
demo_1.0.0.flp (tar，可再压缩)
├── package.json          # 必需：元数据，见 package_json.md
├── data.tar.zst          # 必需：实际文件，后缀可为 .zst/.xz/.gz/.bz2
├── pre_install           # 可选
├── post_install          # 可选
├── pre_remove            # 可选
├── post_remove           # 可选
├── pre_purge             # 可选
├── post_purge            # 可选
├── pre_upgrade           # 可选
├── post_upgrade          # 可选
├── trigger               # 可选：触发器脚本，接收触发器名称作为参数
└── prevent_file          # 可选：卸载时保留的文件清单
```

上面 `data.tar.zst` 的 `.zst` 只是示例，实际只能选择一种负载，且压缩后缀
必须属于 `.zst`、`.xz`、`.gz`、`.bz2`，或者使用未压缩的 `data.tar`。
成员名在校验前会去掉开头的 `/` 和 `./`，但文件必须位于归档根目录。

## package.json

必需。格式、字段和版本约束语法见 [package_json.md](./package_json.md)。
`meta_version` 当前为 `1`。

## 负载归档

负载是名为 `data.tar` 或 `data.tar.<压缩后缀>` 的 tar 归档，内部路径相对于
安装根目录（例如 `usr/bin/demo`、`etc/demo.conf`）。

- 成员名会被规范化：去掉 `/` 与 `./` 前缀；包含 `..` 的路径会被拒绝。
- 支持普通文件、目录、符号链接和硬链接；字符设备、块设备和 FIFO 会被忽略。
- 保留 tar 头中的权限、UID、GID；普通文件会计算 SHA-256，供 `fmpm verify` 使用。
- 目录和链接不计入安装大小。
- 若同时存在多个负载成员，按 `data.tar.zst` → `data.tar.xz` →
  `data.tar.gz` → `data.tar.bz2` → `data.tar` 的优先级选择第一个，其余忽略。
- 负载本身也按魔数识别压缩。当前解压器支持 zstd、gzip 和 xz；`bz2` 后缀
  虽会被识别，但 bzip2 解压尚未实现，因此不要生成 `.bz2` 负载。

示例中的负载可用如下命令生成：

```sh
tar --zstd -cf data.tar.zst -C files .
```

## 生命周期钩子

以下 8 个成员名的内容会被当作 shell/可执行脚本保存：

| 钩子 | 执行时机 |
| --- | --- |
| `pre_install` / `post_install` | 全新安装的前/后 |
| `pre_upgrade` / `post_upgrade` | 已安装包升级或重装的前/后 |
| `pre_remove` / `post_remove` | 卸载（`remove`）的前/后 |
| `pre_purge` / `post_purge` | 彻底清除（`purge`）的前/后 |

具体行为：

- 脚本内容直接保存到 `/var/lib/fmpm/info/<name>:<arch>.<钩子名>`，权限为 `0755`；
  归档中钩子成员自身的权限位不影响执行。
- 执行时先尝试直接执行脚本；若没有可用的 shebang 或无法直接执行，则回退到
  `/bin/sh <脚本>`。工作目录为 `/`，标准输出和标准错误继承自 fmpm 进程。
- 安装与升级的 `pre_*` 钩子失败会中止整个事务，此时尚未改动任何文件；
  `post_*` 钩子以及卸载、清除钩子失败只会输出警告，不会回滚事务。
- 升级判定依据事务开始时该包是否已处于 `installed` 状态：是则执行
  `pre_upgrade`/`post_upgrade`，否则执行 `pre_install`/`post_install`。
- 使用 `--root` 指向非根目录时不会执行任何钩子，因为它们没有在 chroot 中运行。

## trigger 触发器

除生命周期钩子外，根目录还可以有一个固定名为 `trigger` 的脚本，与 `package.json`
同级。`package.json` 的 `triggers` 数组声明该包注册的触发器名称；本包的 `trigger`
脚本就是所有这些触发器共用的实现。字段和声明规则见
[package_json.md](./package_json.md)。

- 以 `/` 开头的条目是文件/目录触发器。安装或升级后，若本包释放的文件（升级时还包括
  被移除的旧文件）等于该路径或位于其下，就会自动触发；卸载或清除后也会按被移除的文件
  路径触发。例如 `triggers` 含 `/usr/trigger2` 时，`/usr/trigger2/a` 会触发它。
- 不以 `/` 开头的条目是手动触发器，只在 `fmpm trigger-run <名称>...` 时执行。
- 自动触发只针对当前处于 `installed` 状态的包；`config-files` 状态的包不再参与。
- 同一个包有多个触发器同时命中时，只调用一次 `trigger` 脚本，并按 `triggers` 中的声明
  顺序把所有命中的名称作为参数传入。例如一次安装同时命中 `trigger1` 和
  `/usr/trigger2`，脚本收到的第一个参数是 `trigger1`，第二个参数是 `/usr/trigger2`。
- 手动命令 `fmpm trigger-run` 可以一次传入多个名称；每个已安装包只会收到自己声明过的
  那些名称，同样按声明顺序传递。没有任何已安装包声明这些名称时命令会报错。
- `trigger` 脚本的执行方式、`--root` 模式下不执行、以及失败只输出警告等行为，与上方
  生命周期钩子相同。触发器不是生命周期钩子，不会在安装前执行。

## prevent_file

可选的受保护文件列表。支持三种写法：

- JSON 字符串数组，例如 `["/etc/demo.conf", "/etc/demo.d/extra.conf"]`；
- JSON 字符串，数组内容为换行分隔的路径；
- 纯文本，每行一个路径。

路径会被规范化为以 `/` 开头的绝对路径并去重。解析出的列表不会直接生效，而是
与负载中实际释放的非目录文件求交集；不属于该包的文件不会进入保护列表。求交集
后的结果保存为 `/var/lib/fmpm/info/<name>:<arch>.conffiles`。

## 安装与卸载语义

- 安装成功后包记录状态为 `installed`。
- `remove` 默认删除该包释放的文件并清理空目录。若存在非空的保护文件列表，
  或包带有 `pre_purge`/`post_purge` 钩子，则受保护文件保留，包记录转为
  `config-files`；此后不能再用 `remove` 删除，必须使用 `purge`。
- `purge` 命令对 `installed` 包先执行卸载流程，再执行清除事务删除残余文件、
  空目录和包记录；对已经是 `config-files` 的包直接清除。
- 升级或重装时，旧版本受保护文件会与新版本进行合并/比较；无法合并的配置差异
  会保留为新文件 `.fmnew`。

## 仓库中的命名

仓库索引中的每个包对应 `packages/<源名>/<架构>/<name>_<version>.flp`。文件名中的
`name`、`version` 与 `package.json` 一致，索引条目还需提供该 `.flp` 文件的
SHA-256 和大小。仓库根目录 `metadata`、`Packages.xz` 与签名格式见
[README.md](./README.md)。

## 构建示例

```sh
mkdir -p files/usr/bin files/etc
printf '#!/bin/sh\necho hi\n' > files/usr/bin/demo
chmod 0755 files/usr/bin/demo
printf 'greeting=hello\n' > files/etc/demo.conf

cat > package.json <<'JSON'
{
  "meta_version": 1,
  "name": "demo",
  "version": "1.0.0",
  "architecture": "x86_64",
  "description": "Demo package",
  "license": "MIT"
}
JSON

tar --zstd -cf data.tar.zst -C files .
printf '["/etc/demo.conf"]' > prevent_file
printf '#!/bin/sh\necho installed demo\n' > post_install
printf '#!/bin/sh\necho "triggered: $@"\n' > trigger

# package.json 中声明 "triggers": ["demo-updated", "/etc/demo.conf"] 后：
# 安装其他包含 /etc/demo.conf 的包会自动运行 trigger；也可手动：
# fmpm trigger-run demo-updated

tar -cf demo_1.0.0.flp package.json data.tar.zst prevent_file post_install trigger
```
