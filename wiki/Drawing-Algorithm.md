# 绘制算法

本项目针对 GPT 结形徽标的几何特点做了专门优化：**细笔画、大面积留白、六重旋转对称、多处镂空、白笔画配黑背景**。

## 1. 分层：先徽标，后背景

目标分两层：

| 层 | 内容 | 为什么 |
| --- | --- | --- |
| 前景 | 白色笔画 + 周围一圈描边（halo） | 白笔画在白画布上本来就「看不见」，黑色描边才是让徽标显形的关键 |
| 背景 | 整块画板涂黑，直到徽标外围 | 最终效果是黑底白徽标 |

顺序很重要：先画前景，徽标轮廓立刻出现；再铺背景，把多余的白色吞掉。如果反过来，先把整块涂黑，徽标就完全看不见了。

## 2. 描边（halo）

`setup.addHalo` 在「近白」花纹像素外侧生成一圈 `halo` 格宽的描边：

- 只有近白花纹需要描边，彩色花纹在白底上本来就可见，不加。
- 描边颜色优先用背景色（这里是黑色），这样背景铺完后描边与背景融为一体，不留接缝。
- 对 `logo-white.png`（180×180，9002 个不透明白像素）默认 `halo=1` 会多出约 1530 个描边格，前景合计约 10532 格。

描边放在**前景层**，因此它会在背景之前被画，约两个周期内徽标就成形。

## 3. 前景：Hilbert 连续分片

前景按 Hilbert 序切成 N 段连续区间，每个 Token 负责一段：

- 段内像素紧邻，Token 移动代价低。
- 已正确的像素直接跳过：白画布上的白色笔画天然「已完成」，不浪费笔数。

## 4. 背景：围绕徽标的距离环

这是最关键的形状优化。

**旧做法**：背景按整块画板的 Hilbert 序从一角开始扫。徽标会在白色荒原里孤零零待很久，四周迟迟不黑。

**新做法**（`orderBackgroundByDistance`）：

1. 以前景所有像素为种子，做 8 邻域 BFS，得到每格到徽标的**切比雪夫距离**（即「第几环」）。
2. 背景按距离从小到大排序；同一环内仍按 Hilbert 序，保持局部性。
3. 效果：
   - 镂空的「负空间」只有 1~2 格远，最先被涂黑；
   - 描边向外生长，轮廓逐渐加粗；
   - 六个旋转对称的叶片同步推进，而不是先画完一片再画下一片。

对真实徽标（前景 10532、背景约 589468 格）验证：前 10000 个背景像素都在徽标 7 格以内，前 20000 个在 20 格以内。

## 5. 背景分块轮转

若背景直接按「环序连续切片」分给 Token，图标周围那一圈会整段归某一个 Token，轮廓只能以单个 Token 的速度生长。

因此背景改为**分块轮转**（`Repartition`）：

- 每 128 个连续环序像素为一块；
- 第 k 个背景 Token 领 `k, k+N, k+2N, …` 块；
- 每块仍是一段紧凑的环弧，移动代价不变；
- 但全部背景 Token 同时参与涂黑徽标周边。

背景很小时块会按比例缩小（`bgBlock = (bgN+bc-1)/bc`），保证每个 Token 都有活干。

## 6. 前景与背景的动态交接

`desiredFGTokens` 按前景完成度决定 Token 归属：

- 前景完成度 ≤ 75%：全部 Token 画前景；
- 之后线性交接给背景；
- 始终留 10% Token 在前景做修补。

由于判定用的是「我们真正画过的像素」（`attempted`），白画布上的天然白色不会被误算成进度，交接不会被提前触发。

## 7. 像素拍卖（自愈）

Token 完成自己分片后，会在**所属层**内拍卖：

- 扫描已知错误（`belief != 目标色`）的像素；
- 代价 = 基础冷却 + 移动距离 × 每格耗时；
- 选代价最小的一个重画。

这样被他人覆盖的像素会自动被最近的 Token 修复。

## 8. 位置与缩放自适应

- `BestPlacement` 用热力图打分：公共流频繁变化 + 声呐频繁覆盖的地方分数高，尽量避开。
- 前景完成度 ≥ 60% 时不搬迁，避免丢掉已有的可见成果。
- 目标尺寸由**参与绘制的 Token 数**决定：`ideal = sqrt(tokens × px_per_token / 前景基础像素数)`，再夹在 `[0.1, max-scale]` 与画板可用范围内。比例可以小于 1（Token 少时缩小），也可以大于 1（Token 多时放大）。
- 一次重建会丢弃已有进度，因此缩放非常克制：
  - Token 池必须稳定一段时间（默认 3 分钟，正式服 6 分钟）；
  - 面积变化不足 1.5 倍（正式服 2 倍）不重建；
  - 每次运行最多 3 次，首次之后至少间隔 10 分钟；
  - 前景完成度 ≥ 20% 后不再为了“放大”而丢弃画面；
  - 前景完成度 ≥ 60% 时无论放大还是缩小都不再重建，接近完成时重建得不偿失；
  - 启动后的第一次检查发生在开始绘制之前，可直接按已有 Token 数定型，避免把时间浪费在明显过大或过小的目标上；之后才启用稳定期限制。

## 9. 参与绘制的 Token 选择

已保存的 Token 与「实际参与绘制」的 Token 是两回事：

- 全部 Token 常驻内存（`pool`），包含因名额不足而暂时闲置的；
- 真正被分片的只有 `toks`（active 池），数量上限由 `-max-tokens`（`PB_MAX_TOKENS`）与服务器的最大槽位数共同决定；
- 名额不足时，**优先选用通过 Access Key 换来的 Token**，剩余名额再按提交顺序分给手动提交 / 批量申请的 Token；
- 名额释放（删除 Token、提高上限、服务器槽位变化）时，闲置 Token 会按同样规则自动补位，并重置其绑定状态重新绑定。

这样即便提交了大量 Token，也能用少量名额控制实际并发，把有限名额留给来源最可靠的凭据。

## 相关代码

- 分层目标与背景环序：[board.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/board.go)
- 分片、交接、拍卖：[sched.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/sched.go)
- Token 池与 Key 优先：[client.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/client.go)、[policy.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/policy.go)
- 读图与描边：[setup.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/setup/setup.go)
- 尺寸与位置：[sizing.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/sizing.go)、[place.go](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/internal/pb/place.go)
