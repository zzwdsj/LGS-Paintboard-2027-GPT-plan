# 协议要点

本项目实现的是 [ikapb 2027 协议](https://github.com/Ikaleio/ikapb/blob/2027/docs/protocol.md) 的客户端部分。这里只记录实现要点，权威定义以官方文档为准。

## 连接

```
wss://<server>/ws?public=1&since=<version>
```

- `public=1`：公共只读流，用来接收快照与增量
- `since=<version>`：从指定版本续传；`0` 表示要一份完整快照
- 绘制数据通过同一连接发送 `BATCH`（绑定 + 绘制）

## 帧类型

| 类型 | 方向 | 说明 |
| --- | --- | --- |
| `RULES` | 下行 | 画板尺寸、声呐半径、冷却参数、槽位上限、公共延迟 |
| `SNAPSHOT` | 下行 | 全量画面（codec 0 = 单层，codec 1 = 三层历史） |
| `PUBLIC` | 下行 | 公共增量（别人画了什么） |
| `TICK` | 下行 | 本次结算：每条绘制的状态、刷子归属、声呐、掉线槽位 |
| `BATCH` | 上行 | 一批绑定 + 一批绘制 |
| `HELLO` | 上行 | 绑定 slot 与 paint token |

所有帧都经过 zstd 压缩。

## RULES 关键字段

```go
type Rules struct {
    W, H          int
    R             int    // 声呐半径
    TPS           uint32 // 每秒 tick
    C0Us          uint64 // 基础冷却（微秒）
    KUs           uint64 // 每格移动耗时（微秒）
    PublicDelayMs uint64 // 公共流延迟
    MaxSlots      uint32
    ...
}
```

`Rules.Strict()` 判断是否处于正式赛制：基础冷却 ≥ 5 s 或公共延迟 ≥ 5 分钟。正式赛制下冷却为 10 s + 1 s/格，策略上必须降低单 Token 负担（`PixelsPerToken`）。

## 绘制结果状态

| 状态 | 含义 | 处理 |
| --- | --- | --- |
| `OK` | 接受 | 更新刷子位置与冷却基准 |
| `COOLING` | 冷却中 | 按返回的剩余时间等待 |
| `NO_PAINT_TOKEN` | 槽位未绑定 | 重发绑定 |
| `BAD_PAINT_TOKEN` | token 无效 | 标记该 Token 失效，停止重试 |
| `BANNED` | 被封禁 | 停止使用该 Token |
| `CLOSED` | 本场已关闭 | 停止绘制 |
| `IP_LIMIT` | IP 限速 | 全局退避 |

## Token 与 Access Key

当前线上 `/api/meta`：

```json
{ "issuance": { "access_mode": "none" } }
```

- `access_mode = "none"`：公测 / 测试阶段。服务器对裸 UID 也发放 token，因此本项目页面**只接受 Access Key**（填写 UID 后由服务器换取 token）；直接提交 paint token 会被 `/api/tokens` 拒绝（`403`，提示改用 Access Key）。
- `access_mode = "luogu"`：正式阶段，页面同时接受 43 位 Access Key 与已签发的 paint token：

```http
POST /api/paint-token
Content-Type: application/json

{"access_key": "<43 字符>"}
```

成功返回 paint token；失败返回 `BAD_ACCESS_KEY`。同一 IP 限制 120 次/分钟，且每次换取会令旧 token 失效。

本项目已做兼容：

1. 页面提交 Access Key 时先**持久化密钥**，再尝试换取 token。
2. 换取成功的 token 自动加入绘制队列。
3. `ReclaimLoop` 每 2 分钟检查一次 `/api/meta`，一旦 `access_mode` 变为 `luogu`，自动为所有「已存密钥但无 token」的条目补换 token。
4. 阶段切换同时触发一次目标重建（`Bot.RefreshTarget`）：测试阶段徽标下方的 `paint.zzwdsj.cc.cd` 题注在正式阶段被抹掉，缩放与位置保持不变。
5. `/api/log` 同时接受 token 和 Access Key，自动识别。
6. 提交入口按阶段收口：测试阶段 `/api/tokens` 返回 `403` 并提示提交 Access Key，正式阶段恢复接受 paint token；阶段值缓存在内存中（1 分钟），并通过 `/api/stats` 的 `access_mode` 字段暴露给页面。

## 声呐（Sonar）

每次绘制成功后，服务器在半径 `R` 的菱形范围内回传颜色。这让我们能看到**别人在我方区域做了什么**，即使公共流还延迟 10 分钟。`Board.ApplySonar` 用它做两件事：

- 直接修正 belief（比公共流新鲜）
- 统计 `liveBad` / `liveOK`，作为「这块区域是否被针对」的证据

## 相关代码

- 编解码：[protocol.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/protocol.go)
- 连接与重试：[client.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/client.go)
- Access Key 换取：[setup.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/setup/setup.go)
