# 架构说明

## 总体结构

```
             ┌──────────────────────────────┐
             │        wss://<server>/ws      │
             └──────────────┬───────────────┘
                            │ 快照 / 公共增量 / TICK
┌───────────────────────────┴────────────────────────────┐
│ cmd/server                                             │
│  ├── internal/webui   HTTP 页面、API、后台、Token 仓库  │
│  ├── internal/setup   读图、缩放、描边、构建分层目标     │
│  └── internal/pb                                       │
│        ├── protocol.go 编解码与帧类型                   │
│        ├── client.go   WebSocket 连接、绑定、绘制循环    │
│        ├── board.go    画板状态与 Hilbert 排序           │
│        ├── sched.go    分片、拍卖、前后景交接            │
│        ├── place.go    位置搜索                         │
│        ├── sizing.go   按 Token 数量估算可用尺寸         │
│        └── policy.go   运行期可调策略                   │
└────────────────────────────────────────────────────────┘
```

## 数据流

1. **启动**：`setup.FetchMeta` 读取 `/api/meta`，拿到画板尺寸与 `access_mode`。
2. **建目标**：`setup.BuildTarget` 读图 → 按整数倍放大 → 记录不透明格 → `addHalo` 给近白笔画加描边 → `BuildLayeredTarget` 生成「前景 + 背景」两层目标。
3. **连画板**：`pb.Bot` 建立 WebSocket，收到 `RULES` 后按冷却时间与移动代价建模。
4. **绑 Token**：Token 来自 `data/tokens.json`（页面提交并持久化）或 `-tokens`；每个 Token 绑定一个 slot。
5. **调度**：`Engine.Step` 为每个空闲 Token 选一个需要重画的像素，发出 `PAINT`。
6. **反馈**：`RESULT` 更新成功/拒绝计数与冷却；公共增量与快照持续修正 `Board` 的像素认知。
7. **自愈**：已画对的像素被他人覆盖时，`Board` 的 belief 变为错误，下一轮调度自动重画。

## 画板状态（Board）

`Board` 同时保存三种视图：

- `pub`：公共流看到的最新画面
- `l1` / `l2`：历史层，用于解码增量里的「回退色」
- `bel` / `belTick` / `known`：我们**相信**的每个像素颜色，以及该观测的 tick

只有 tick 更新的观测才会写入 `bel`，因此延迟到达的公共增量不会覆盖更新鲜的 TICK 声呐数据。

此外还有热力图（20×20 网格）：

- `heat`：非本项目调色板的公共变更，代表「这块地方有人在动」
- `liveBad` / `liveOK`：Token 声呐对本项目已画对像素的覆盖 / 确认计数

`RegionScore` 把三者按矩形汇总，供位置搜索打分。

## 目标（Target）

```go
type Target struct {
    W, H     int
    Idx      []uint32 // 按 Hilbert 曲线排序的像素下标
    Colors   []uint32 // 与 Idx 对应的目标色
    Pos      []int32  // 像素下标 → 在 Idx 中的位置
    PhaseEnd int      // 前景层结束位置；0 表示单层
    SrcW, SrcH int    // 未放大前的源尺寸
    OffX, OffY int    // 目标左上角
}
```

- 单层目标：`PhaseEnd == 0` 或 `== Len()`（见 `ForegroundCount`）。
- 双层目标：`[0, PhaseEnd)` 是前景（徽标），`[PhaseEnd, Len())` 是背景。
- `Pos` 让「已知像素下标」能 O(1) 映射到调度位置；不在目标里的像素为 `-1`。

## 为什么用 Hilbert 曲线

相邻的调度位置在物理上也相邻，Token 每次移动的距离小，`C0 + K·d` 的移动代价低。目标构建、前景分片、背景环排序都以 Hilbert 序作为基础序。

## 相关代码

- 状态与排序：[board.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/board.go)
- 调度与分片：[sched.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/sched.go)
- 位置搜索：[place.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/place.go)
- 尺寸模型：[sizing.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/sizing.go)
