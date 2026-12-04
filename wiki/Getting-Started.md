# 快速开始

## 环境

- Go 1.25+
- 能访问画板服务器的网络
- 测试阶段：洛谷 UID + 43 位 Access Key；正式阶段：paint token（32 位十六进制 UUID）或 Access Key

## 构建

```bash
go build -o paintboard-server ./cmd/server
go build -o paintboard-bot    ./cmd/bot
```

## 最小运行

```bash
./paintboard-server \
  -target assets/logo-white.png \
  -bg '#000000' \
  -halo 1
```

启动后：

1. 打开 <http://localhost:8080>
2. 在输入框粘贴凭据并提交：
   - 测试阶段（`access_mode = "none"`）：只接受 Access Key，需同时填写洛谷 UID，由服务器换取 token；
   - 正式阶段（`access_mode = "luogu"`）：接受 paint token 或 Access Key。
3. 页面会显示绑定状态、前景进度、当前层（前景/背景）与画板位置
4. 测试阶段徽标下方会自动绘制一行 `paint.zzwdsj.cc.cd`（随徽标大小缩放）；正式阶段该行自动消失

Token 会被持久化到 `data/` 目录，重启后自动恢复，不需要重复提交。

## 只跑命令行 Bot

```bash
./paintboard-bot \
  -target assets/logo-white.png \
  -tokens <token1>,<token2> \
  -duration 10m
```

`-duration 0` 表示一直运行。Bot 不启动 Web 服务，适合临时验证。

## 常用参数

| 参数 | 环境变量 | 默认值 | 说明 |
| --- | --- | --- | --- |
| `-addr` | `PB_ADDR` | `:8080` | HTTP 监听地址 |
| `-data` | `PB_DATA` | `data` | 持久化目录 |
| `-server` | `PB_SERVER` | `https://pb.ika.zip` | 画板服务器 |
| `-target` | `PB_TARGET` | 空 | 目标图片 |
| `-rect` | `PB_RECT` | 空 | 纯色矩形目标 `x,y,w,h` |
| `-color` | `PB_COLOR` | `#000000` | 矩形颜色 |
| `-bg` | `PB_BG` | `#000000` | 画完目标后覆盖的背景色，空/`none` 关闭 |
| `-scale` | `PB_SCALE` | `1` | 初始缩放倍数，可小于 1（缩小）或大于 1（放大） |
| `-x` / `-y` | `PB_X` / `PB_Y` | `-1` | 目标左上角，`-1` 自动居中 |
| `-halo` | `PB_HALO` | `1` | 近白花纹外侧描边宽度 |
| `-px-per-token` | `PB_PX_PER_TOKEN` | `85` | 每个 Token 负责的前景像素数；据此自动放大/缩小目标（0 关闭自动缩放） |
| `-max-scale` | `PB_MAX_SCALE` | `4` | 自动缩放的上限 |
| `-move` | `PB_MOVE` | `180s` | 自动搬迁检查间隔，`0` 关闭 |
| `-move-bad` | `PB_MOVE_BAD` | `0.5` | 触发搬迁的覆盖比例 |
| `-max-tokens` | `PB_MAX_TOKENS` | `0` | 实际参与绘制的 Token 上限，0 = 全部使用；超出时优先使用 Access Key 换来的 Token |
| `-admin-password` | `PB_ADMIN_PASSWORD` | 空 | 后台密码，空则首次启动自动生成 |

## 验证是否在工作

```bash
curl -s https://你的站点/api/stats
```

关键字段：

- `running`：进程是否在运行
- `bound` / `tokens`：当前参与绘制的 / 全部已提交的 Token 数
- `fg_done` / `fg_total`：前景（徽标）进度
- `layer`：0 = 画前景，1 = 画背景
- `access_mode`：`none` = 测试阶段（页面只收 Access Key），`luogu` = 正式阶段（接受 paint token）
- `paints_ok` / `paints_reject`：成功 / 被拒的笔数
