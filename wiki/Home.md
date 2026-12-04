# 洛谷冬日画板 GPT 计划

一个面向 [ikapb 2027 画板协议](https://github.com/Ikaleio/ikapb/blob/2027/docs/protocol.md) 的自动化绘制项目：把一张 GPT 结形徽标画到 1000×600 的公共画板上，并在被人覆盖后自动修复、自动调整位置与缩放。

## 组成

| 部分 | 路径 | 作用 |
| --- | --- | --- |
| 服务端 | `cmd/server` | 常驻进程：连接画板、调度绘制、托管 Web 前端与后台 |
| 独立 Bot | `cmd/bot` | 一次性命令行绘制工具，适合本地调试 |
| 协议与调度 | `internal/pb` | WebSocket 协议、画板状态、绘制引擎、自适应缩放与搬迁 |
| 目标构建 | `internal/setup` | 读图、缩放、描边（halo）、分层、颜色解析、Token 换取 |
| Web 前端 | `internal/webui` | 页面、提交 Token / Access Key、查询日志、后台管理 |

## 在线实例

- 站点：<https://paint.zzwdsj.cc.cd>
- 后台：`/admin`（需要管理密码）
- 健康检查：`/healthz`
- 实时统计：`/api/stats`

## 快速开始

```bash
go build -o paintboard-server ./cmd/server
./paintboard-server -target assets/logo-white.png
```

打开 <http://localhost:8080>，提交凭据即可开始绘制：测试阶段仅接受 Access Key（需填写洛谷 UID），正式阶段也接受 paint token。

## 文档

- [快速开始](Getting-Started)
- [架构说明](Architecture)
- [绘制算法](Drawing-Algorithm)
- [协议要点](Protocol)
- [Web 界面与 API](Web-UI-and-API)
- [部署与运维](Deployment)
- [排障与常见问题](Operations)
