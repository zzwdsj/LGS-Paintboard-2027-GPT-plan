# 排障与常见问题

## 徽标看不见

- 确认 `-halo` 大于 0。白色笔画在白画布上不可见，黑色描边才是让徽标显形的关键。
- 确认 `-bg` 是深色（默认 `#000000`）。背景用浅色时描边会取背景色，轮廓会消失。
- 确认前景阶段已完成：`/api/stats` 中 `layer` 应最终变为 `1`。

## `fg_done` 一上来就接近满值

正常。白画布上本来就有大量白色像素，与徽标的白色笔画一致，被视为「已完成」。真正的进度以我们**实际画过**的像素为准（`attempted`），交接到背景层不会被提前触发。

## 绑定一直失败

| 日志 | 原因 | 处理 |
| --- | --- | --- |
| `BAD_PAINT_TOKEN` | token 无效或已过期 | 重新提交；Access Key 模式下点「重新换取」 |
| `NO_PAINT_TOKEN` | 槽位尚未绑定 | 正常重试，通常几秒内成功 |
| `COOLING` | 冷却中 | 等待，不要手动干预 |
| `IP_LIMIT` | 同 IP 请求过多 | 降低 token 数或等待 1 分钟 |
| `BANNED` | 被服务器封禁 | 该 token 已停用，换一个 |

## 换了 Access Key 后 token 失效

官方规定每次换取都会让旧 paint token 失效，且同一 UID 同时只有一个有效 Access Key。若在别处重新生成了 key，需要把新 key 提交到本服务。

## `POST /api/paint-token` 返回 `BAD_ACCESS_KEY`

- 确认是 43 位、无空格的 Access Key；
- 确认用的是同一账号；
- 确认没有在别处刷新过 key（刷新即失效旧的）。

## 位置被抢占 / 反复被覆盖

- `BestPlacement` 会避开热力高的区域，但画板本身拥挤时仍可能被覆盖；
- `winningRatio = 0.6`：前景完成度超过 60% 时不再搬迁，避免丢掉已有成果；
- 若长期被针对，可考虑缩小目标（调低 `-max-scale` 或增大 `-px-per-token`），让单 Token 负责的区域更小、修复更快。

## 背景阶段不动

`Phase() != 0` 时不会自动搬迁，这是有意设计的：背景铺满整块画板，移动没有意义。

## 服务启动即退出

按顺序检查：

```bash
./paintboard-server -target assets/logo-white.png
```

常见原因：

- `FetchMeta` 失败：网络不通或 `-server` 写错；
- `unsupported protocol`：服务端协议版本不是 1；
- `target has no pixels`：图片全透明或 alpha 阈值把所有像素都丢了。

## 页面提交没反应

- 检查浏览器控制台是否有 CORS/网络错误；
- `POST /api/tokens` 限流 60 次/分钟/IP，触发后返回 429；
- 静态资源带 `no-cache`，若仍看到旧页面，强制刷新一次。

## 后台登录不上

- 密码在首次启动时自动生成并打印在日志里，可用 `journalctl -u paintboard | grep -i password` 查找；
- 也可以在 `paintboard.env` 中设置 `PB_ADMIN_PASSWORD` 后重启；
- cookie 失效后重新登录即可。

## 如何判断实例健康

```bash
curl -s https://<站点>/healthz          # 200
curl -s https://<站点>/api/stats        # running=true, paints_ok 持续增长
```

若 `paints_ok` 长时间不增长：

1. 看 `tokens` / `bound` 是否为 0；
2. 看日志是否有 `BATCH` 发送失败或 `BAD_PAINT_TOKEN`；
3. 确认画板服务器本身在线。
