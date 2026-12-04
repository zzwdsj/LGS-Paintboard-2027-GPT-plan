# 部署与运维

线上实例运行在一台 VPS 上，由 GitHub Actions 在 `main` 分支更新时自动构建并发布。

## 目录约定

| 路径 | 内容 |
| --- | --- |
| `/opt/paintboard/paintboard-server` | 当前二进制 |
| `/opt/paintboard/paintboard-server.bak` | 上一次的二进制（回滚用） |
| `/opt/paintboard/paintboard.env` | 环境变量，`systemd` 加载 |
| `/opt/paintboard/data/` | Token、Access Key、日志、策略的持久化目录 |

## systemd 服务

`/etc/systemd/system/paintboard.service`：

```ini
[Unit]
Description=Paintboard GPT bot
After=network-online.target
Wants=network-online.target

[Service]
Type=simple
WorkingDirectory=/opt/paintboard
EnvironmentFile=/opt/paintboard/paintboard.env
ExecStart=/opt/paintboard/paintboard-server
Restart=always
RestartSec=5

[Install]
WantedBy=multi-user.target
```

常用命令：

```bash
systemctl status paintboard
systemctl restart paintboard
journalctl -u paintboard -f
```

## 环境变量

| 变量 | 建议值 |
| --- | --- |
| `PB_ADDR` | `127.0.0.1:8080`（由 nginx 反代） |
| `PB_DATA` | `/opt/paintboard/data` |
| `PB_SERVER` | `https://pb.ika.zip` |
| `PB_TARGET` | `/opt/paintboard/assets/logo-white.png` |
| `PB_BG` | `#000000` |
| `PB_HALO` | `1` |
| `PB_PX_PER_TOKEN` | `85` |
| `PB_MAX_TOKENS` | `0`（0 = 不限制，实际参与绘制的数量；优先使用 Access Key Token） |
| `PB_ADMIN_PASSWORD` | 由仓库 secret 注入 |

## 自动部署流程

[deploy.yml](https://github.com/zzwdsj/LGS-Paintboard-2027-GPT-plan/blob/main/.github/workflows/deploy.yml) 在 `push` 到 `main` 或手动触发时执行：

1. checkout + 安装 Go 1.25
2. `CGO_ENABLED=0 GOOS=linux GOARCH=amd64 go build -trimpath -ldflags="-s -w"`
3. 校验 `VPS_SSH_KEY` / `VPS_HOST` / `VPS_USER` 三个 secret 是否存在
4. 用 `scp` 上传到 `/opt/paintboard/paintboard-server.new`
5. 若配置了 `PB_ADMIN_PASSWORD`，写入 `paintboard.env`
6. `cp` 备份旧二进制 → `mv` 新二进制 → `systemctl restart paintboard`
7. 轮询 `http://127.0.0.1:8080/admin` 最多 10 秒，确认服务可用

## 仓库 Secrets

| 名称 | 说明 |
| --- | --- |
| `VPS_HOST` | 服务器地址 |
| `VPS_USER` | SSH 用户 |
| `VPS_SSH_KEY` | SSH 私钥（对应服务器 `authorized_keys`） |
| `PB_ADMIN_PASSWORD` | 后台密码，可选 |

## nginx 反代

```nginx
server {
    listen 443 ssl http2;
    server_name paint.example.com;

    location / {
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Real-IP $remote_addr;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Forwarded-Proto $scheme;
        proxy_read_timeout 300s;
    }
}
```

WebSocket 由浏览器直连画板服务器，不经过本服务，因此这里不需要 `Upgrade` 头。

## 本地验证部署

```bash
go build ./... && go vet ./... && go test ./...
go build -o /tmp/pb ./cmd/server
/tmp/pb -addr 127.0.0.1:18097 -data /tmp/pb-data -admin-password testpw123 \
  -target assets/logo-white.png -bg '#000000' -halo 1
curl -s http://127.0.0.1:18097/api/stats
```

## 回滚

```bash
ssh <user>@<host> 'cd /opt/paintboard && cp paintboard-server.bak paintboard-server && systemctl restart paintboard'
```

或用 GitHub Actions 页面手动 `Re-run` 上一个成功的部署。
