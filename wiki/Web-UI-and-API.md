# Web 界面与 API

## 页面

| 路径 | 说明 |
| --- | --- |
| `/` | 主页面：提交凭据、实时状态、日志查询 |
| `/admin` | 后台：Token 列表、Access Key、运行统计、策略调整 |
| `/target.png` | 当前目标图预览 |
| `/healthz` | 健康检查，返回 `200` |
| `/api/stats` | 公开统计 |

## 公开 API

### `POST /api/tokens`

提交一个或多个 paint token。

```json
{"tokens": ["<32 位十六进制>", "..."]}
```

也可用单数字段 `{"token": "..."}`。返回：

```json
{"results": [{"masked": "...", "id": "...", "ok": true, "status": "queued", "message": "已加入绘制队列，稍后自动绑定"}]}
```

状态：`queued` / `stored` / `duplicate` / `full` / `invalid`。`stored` 表示 Token 已保存但当前超出「参与绘制上限」，名额空出后会自动启用。限流 60 次/分钟/IP。

**阶段限制**：当上游 `/api/meta` 的 `issuance.access_mode` 为 `"none"`（测试阶段）时，本接口返回 `403`，提示改用 Access Key；正式阶段（`"luogu"`）恢复接受 paint token。页面会根据 `/api/stats` 的 `access_mode` 自动切换文案，并在提交前拦截 token。

### `POST /api/claim`

用洛谷 UID + Access Key 换取 paint token。`uid` 必填，`access_keys` 可批量。

```json
{"uid": 123456, "access_keys": ["<43 字符>", "..."]}
```

每个 key 都会先持久化，再尝试换取。返回附带 `stored`、`paint_token`（成功后）。限流 20 次/分钟/IP。

### `POST /api/reclaim`

为所有「已存密钥但无 token」的条目重新换取。幂等，限流 6 次/分钟。

### `GET /api/keys`

列出已保存的 Access Key（脱敏）。

```json
{"keys": [{"masked": "abcd…wxyz", "uid": 123456, "added": 1700000000, "has_token": true}], "count": 1}
```

### `GET /api/log?token=<token 或 Access Key>`

查询某个凭据的绑定日志。自动识别 32 位 token 与 43 位 Access Key。

```json
{"found": true, "token": {...}, "stats": {"tokens": 110, "bound": 110, "paints_ok": 1032430, ...}}
```

### `GET /api/stats`

```json
{
  "running": true,
  "tokens": 110, "bound": 110,
  "all_tokens": 150,
  "access_keys": 3,
  "paints_ok": 1032430, "paints_reject": 0,
  "version": 205696020,
  "target_px": 600000,
  "pos_x": 308, "pos_y": 428,
  "img_w": 152, "img_h": 150,
  "board_w": 1000, "board_h": 600,
  "fg_done": 9831, "fg_total": 10532,
  "layer": 1, "scale": 1,
  "access_mode": "none"
}
```

| 字段 | 含义 |
| --- | --- |
| `tokens` / `bound` | 当前参与绘制的 Token 数 / 其中已绑定的数量 |
| `all_tokens` | 已保存的全部 Token 数（含超出上限、暂不参与绘制的） |
| `target_px` | 目标总像素（含背景层） |
| `fg_done` / `fg_total` | 前景（徽标）完成数 / 总数 |
| `layer` | 0 = 前景阶段，1 = 背景阶段 |
| `scale` | 当前缩放倍数 |
| `access_mode` | 上游阶段：`none` = 测试（仅接受 Access Key），`luogu` = 正式（接受 paint token）；尚未读取成功时为空字符串 |
| `pos_x` / `pos_y` | 目标左上角在画板上的位置 |

## 后台 API

所有 `/admin/api/*` 需要先登录：

```bash
curl -c jar.txt -X POST -H 'Content-Type: application/json' \
  -d '{"password":"<管理密码>"}' https://<站点>/admin/api/login

curl -b jar.txt https://<站点>/admin/api/tokens
```

主要端点：

| 方法 | 路径 | 说明 |
| --- | --- | --- |
| `POST` | `/admin/api/login` | 登录，成功写入 cookie |
| `POST` | `/admin/api/logout` | 退出 |
| `GET` | `/admin/api/session` | 当前会话状态 |
| `POST` | `/admin/api/password` | 修改管理密码 |
| `GET` | `/admin/api/overview` | 运行概览 |
| `GET` / `POST` | `/admin/api/tokens` | 列出 / 批量添加 Token |
| `DELETE` | `/admin/api/tokens/item?id=…` | 删除单个 Token |
| `GET` / `DELETE` | `/admin/api/keys?key=…` | 列出 / 删除 Access Key |
| `GET` / `POST` | `/admin/api/policy` | 读取 / 修改运行策略 |
| `POST` | `/admin/api/relocate` | 立即更新位置（按当前地形重新选点） |
| `POST` | `/admin/api/resize` | 立即更新大小（按当前 Token 数量重新定型） |
| `POST` | `/admin/api/reclaim` | 手动触发重新换取 |
| `GET` / `POST` | `/admin/api/test-claim` | 查询 / 启动测试阶段批量申请 Token |
| `GET` | `/admin/api/logs?token=…` | 查询绑定与绘制日志 |
| `GET` | `/admin/api/lookup?q=…` | 按 token 或 Access Key 反查 |

### 二次密码验证

影响较大的操作除了登录 cookie 外，还必须在请求体里再次携带管理密码，密码错误返回 403：

- 立即更新位置、立即更新大小
- 修改运行策略
- 批量添加 / 删除 Token
- 删除 Access Key、重新换取
- 测试阶段批量申请 Token

```bash
curl -b jar.txt -X POST -H 'Content-Type: application/json' \
  -d '{"password":"<管理密码>"}' https://<站点>/admin/api/relocate
```

`relocate` / `resize` 会立即重建画面并清零当前进度，返回 `{"ok":true,"moved":…,"message":…}`（`resize` 对应 `resized`）。

### 测试阶段批量申请

公测期间官方 `access_mode=none`，仅凭 UID 即可换取 paint token。后台的「测试阶段批量申请」会按起始 UID 递增地申请任意数量（上限 2000）的 Token：

```bash
curl -b jar.txt -X POST -H 'Content-Type: application/json' \
  -d '{"uid":1,"count":10,"password":"<管理密码>"}' https://<站点>/admin/api/test-claim

curl -b jar.txt https://<站点>/admin/api/test-claim   # 查询进度
```

- 同一 UID 重复申请会让旧 Token 失效，因此必须使用不同 UID，接口会自动按 `uid, uid+1, …` 递增。
- 每次申请间隔 600ms（约 100 次/分钟，低于官方同 IP 120 次/分钟的限制）；连续失败 10 次自动中止。
- 仅当 `/api/meta` 返回 `access_mode=none` 时可用；任务运行中再次提交返回 409。
- 申请到的 Token 来源记为「手动/申请」，不占用 Access Key Token 的优先名额。

## 前端行为

- 主页每 3 秒拉取一次 `/api/stats`
- 提交框接受 token 与 Access Key，自动分辨
- token 列表与 Access Key 列表都做脱敏展示
- 静态资源带 `no-cache`，避免更新后浏览器仍用旧页面

## 相关代码

- 路由与处理：[server.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/webui/server.go)、[admin.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/webui/admin.go)
- 持久化：[store.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/webui/store.go)
