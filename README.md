# Skill Vault

> 私人 Skill 管理系统：把值得复用的 AI 能力收进一座自己的图书馆。

一个单管理员、单容器部署的私人知识库。它保存 Skill 的不可变版本、完整文件附件、分类与标签，支持只读分享、ZIP 导入、公开 GitHub 固定提交导入、备份恢复，以及让受信任 Agent 通过 **MCP** 直接维护你的 Skill 库。

**技术栈**：Go 1.24 · 内嵌 React 19 + Vite · SQLite（纯 Go 驱动）· 单个 scratch 容器 · GitHub Actions + GHCR · Docker Compose

---

## 快速开始（本地体验）

需要 Go 1.24+。前端构建产物已提交在 `internal/web/appdist`，运行前不必安装 Node；只有修改 `frontend/` 后才需要重新构建前端。

```powershell
$env:SKILLS_ACCESS_PASSWORD = '换成你的管理密码'
$env:SKILLS_LOCAL_HTTP = '1'
$env:SKILLS_LISTEN_ADDR = '127.0.0.1:18080'
$env:SKILLS_DATA_DIR = (Join-Path (Get-Location) '.data\local')
go run ./cmd/skill-web
```

打开 <http://127.0.0.1:18080/>，用设置的密码登录，进入 `/app` 管理台。

> 本地 HTTP 模式仅用于本机验收。生产部署使用 HTTPS 反向代理与管理员密码文件；反向代理地址等可选加固变量见下文。

## 生产部署（Docker Compose / docker run）

镜像发布在公开 GHCR：

```text
ghcr.io/jingyuan9527/private-skill-hub:v0.3.1
```

完整步骤、反向代理要求、升级与回退见 [docs/deployment.md](docs/deployment.md)。长期运行推荐 `docker-compose.yml`（默认带全套容器加固）；只想一条命令跑起来用下面的 `docker run` 最简版。

### 方式一：Docker Compose（推荐）

先准备管理员密码文件（放在仓库外）。容器以 UID/GID `65532` 运行，而文件型 secret 保留宿主机属主与权限，密码文件必须让 `65532` 可读（`root:root 0600` 会让容器启动失败）：

```sh
sudo install -d -m 0750 -o root -g 65532 /etc/skill-hub
printf '%s\n' '<强密码>' | sudo tee /etc/skill-hub/access-password >/dev/null
sudo chown root:65532 /etc/skill-hub/access-password
sudo chmod 0640 /etc/skill-hub/access-password
```

仓库根目录提供 `docker-compose.yml`。复制并编辑运维环境文件：

```sh
cp .env.example /etc/skill-hub/skill-hub.env
# 编辑 /etc/skill-hub/skill-hub.env，替换所有示例值
docker compose --env-file /etc/skill-hub/skill-hub.env up -d
```

`.env.example` 关键变量：

| 变量 | 说明 |
| --- | --- |
| `SKILLS_IMAGE` | 发布标签或不可变 digest，例如 `ghcr.io/jingyuan9527/private-skill-hub:v0.3.1` |
| `SKILLS_ACCESS_PASSWORD_HOST_FILE` | 管理员密码文件的宿主机路径 |
| `SKILLS_PUBLIC_BASE_URL` | 可选：对外 HTTPS 源，例如 `https://skills.example.com`；不填时按反向代理传入的 Host 与 `X-Forwarded-Proto` 生成分享链接 |
| `SKILLS_TRUSTED_PROXIES` | 可选：反向代理 IP 或 CIDR；填写后只信任这些来源的转发头，不填时不校验转发来源（须确保端口只暴露给反向代理） |
| `SKILLS_IMPORT_ROOT` | 容器内只读挂载的本地导入根目录，默认 `/srv/skill-imports` |
| `SKILLS_IMPORT_MAX_FILE_BYTES` / `SKILLS_IMPORT_MAX_TOTAL_BYTES` / `SKILLS_IMPORT_MAX_FILES` | 导入与 MCP 附件限制 |

Compose 默认不发布宿主机端口，仅在 Compose 网络内 `expose: 8080`：代理容器接入同一网络时转发到 `http://skill-web:8080`；代理装在宿主机上时取消 `docker-compose.yml` 中 `ports` 两行注释（只绑定 `127.0.0.1:8080:8080`）。`SKILLS_PUBLIC_BASE_URL` 与 `SKILLS_TRUSTED_PROXIES` 保持注释即可启动；需要固定对外域名或限制转发来源时再取消注释并填写。

### 方式二：docker run（最简）

镜像已内置默认值：监听 `0.0.0.0:8080`、数据目录 `/data`、导入根目录 `/srv/skill-imports`、健康检查、非 root（UID/GID `65532`）。唯一必填的是管理员密码：

```sh
docker volume create skill-data
docker run -d --name skill-vault --restart unless-stopped \
  -p 127.0.0.1:8080:8080 -v skill-data:/data \
  -e SKILLS_ACCESS_PASSWORD='换成你的强密码' \
  ghcr.io/jingyuan9527/private-skill-hub:v0.3.1
```

- `-p 127.0.0.1:8080:8080` 只发布回环地址，由宿主机 HTTPS 反向代理转发。反向代理必须设置 `X-Forwarded-Proto: https`，否则应用返回 403“必须通过 HTTPS 入口访问”。
- `SKILLS_ACCESS_PASSWORD` 会出现在 `docker inspect` 中；长期运行请按方式一准备密码文件，改用 docs/deployment.md 中的加固版命令（挂到 `/run/secrets/skills_access_password` 即可，镜像已默认该路径）。
- 可选 `SKILLS_TRUSTED_PROXIES`：设置后只承认这些 IP/CIDR 转发的请求，其他来源返回 403。宿主机代理经 `127.0.0.1:8080` 转发且使用默认 Docker 网桥时通常是 `172.17.0.1/32`，用 `docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}'` 确认；代理在 Compose 网络内时填代理容器 IP。
- 可选 `SKILLS_PUBLIC_BASE_URL`：固定分享链接中的对外 HTTPS 源，例如 `https://skills.example.com`；不填时按请求的 Host 与 `X-Forwarded-Proto` 推导。
- 会话时长、导入限制等其余变量都有内置默认值，按需加 `-e` 覆盖；需要“服务器目录导入”时追加 `-v /srv/skill-imports:/srv/skill-imports:ro` 即可，无需再设置 `SKILLS_IMPORT_ROOT`。

Compose 默认开启只读根文件系统、`no-new-privileges`、丢弃全部 capabilities；最简 `docker run` 只保留镜像内置的非 root、监听、健康检查与 `/tmp`，需要同等加固时用 docs/deployment.md 的加固版命令。`docker run` 示例只绑定 `127.0.0.1:8080`，由已有的 HTTPS 反向代理终止 TLS 并转发给容器，健康端点为 `/healthz`。

## 功能总览

| 领域 | 能力 |
| --- | --- |
| 访问控制 | 单管理员访问密码、会话 Cookie、CSRF、登录限速、可信代理与 HTTPS 约束 |
| Skill 编写 | 创建、编辑 `SKILL.md`、Markdown 安全预览、位图/文本附件预览、规范 ZIP 下载 |
| 版本 | 不可变版本历史、行级差异比较、恢复旧版本为新版本、乐观并发（revision）保护 |
| 导入 | ZIP 包、受控服务器目录、公开 GitHub 仓库/目录固定到指定提交；扫描候选后再确认导入 |
| 组织 | 单层主分类、多标签、关键词搜索（名称/简介/标签/`SKILL.md`/附件名）与组合筛选 |
| 生命周期 | 归档、取消归档、确认式永久删除；归档即时失效分享链接 |
| 只读分享 | 固定版本能力链接、到期与撤销、安装 HTML、ZIP 下载；归档/删除立即失效，取消归档不会复活 |
| Agent 清单 | 同一个分享地址按 `Accept: application/json` 返回安装清单，含文件/包 SHA-256 与绝对 ZIP URL |
| MCP 维护 | 页面管理项目级 MCP Key；内嵌 `/mcp` 向 Agent 提供 18 个 Skill 维护工具 |
| 数据安全 | 可选密码加密完整备份（PBKDF2-SHA256 + AES-256-GCM）、整库恢复、失败不改变现有数据 |
| 升级 | 迁移前内部快照、失败不监听、旧二进制拒绝新库、旧备份配套回退验证 |

## MCP：让 Agent 维护 Skill

管理台左侧 **MCP 接入**（`/app/mcp`）创建和撤销项目级 Key。

- **端点**：`https://<公网域名>/mcp`
- **协议**：无状态 Streamable HTTP，仅 `POST`；JSON-RPC 2.0
- **认证**：每个请求带 `Authorization: Bearer mcp_…`；不依赖 Cookie / CSRF
- **Key**：明文只在创建时显示一次；数据库仅存 SHA-256 哈希；可撤销、重启后保持撤销；不写入日志、备份、导出

客户端配置示例：

```json
{
  "mcpServers": {
    "skill-vault": {
      "type": "http",
      "url": "https://skills.example.com/mcp",
      "headers": {
        "Authorization": "Bearer mcp_REPLACE_WITH_YOUR_KEY"
      }
    }
  }
}
```

Agent 会先调用 `initialize`、`tools/list`，再通过 `tools/call` 维护 Skill。全部 18 个工具：

- 阅读：`list_skills`、`get_skill`、`list_skill_versions`、`get_skill_version`、`compare_skill_versions`
- 维护：`create_skill`、`update_skill`、`restore_skill_version`
- 组织：`list_categories`、`create_category`、`stop_category`、`move_skill_category`、`list_tags`、`create_tag`、`stop_tag`、`assign_skill_tags`
- 状态：`archive_skill`、`unarchive_skill`

约定：

- 所有针对已有 Skill 的写入都要提供读取时的 `expectedRevision`；更新内容与版本恢复还要 `expectedVersion`。过期即返回冲突，不会静默覆盖。
- 内容或附件变化会生成不可变新版本；仅元数据变化只推进 revision。
- 附件以完整文件集原子读写，沿用导入的路径安全、大小/数量限制。
- MCP **不提供**永久删除、密码/部署设置、会话、Key 管理、备份恢复或升级操作。

完整协议、工具参数与错误说明见 [docs/mcp.md](docs/mcp.md)。

## 本地开发

### 前端

```sh
cd frontend
npm ci
npm run build   # 输出到 frontend/dist
```

Go 二进制通过 `internal/web/appdist` 内嵌前端。修改 `frontend/` 后需要把 `frontend/dist` 复制覆盖到 `internal/web/appdist`，再提交两者；Docker/CI 会自动完成同样步骤。登录页样式位于 `internal/web/logindist/login.css`，同样被内嵌。

### 质量检查

```sh
go test ./... -count=1 -timeout 20m
go vet ./...
go build ./...
```

集成测试会构建真实 Go 二进制、启动真实 HTTP 服务与 SQLite 文件，不使用内部 mock。Windows 上冷缓存首次全量测试可能需要 10 分钟以上，建议加 `-timeout 20m`。

### 项目结构

```text
cmd/skill-web/          Go 入口、健康检查与优雅退出
internal/config/        环境变量加载与生产边界校验
internal/store/         SQLite 模式迁移、Skill/版本/附件/组织/归档/MCP Key 存储
internal/web/           HTTP 路由、会话与 CSRF、管理 API、分享、备份、MCP 协议与 React 托管
internal/web/appdist/   内嵌 React 生产产物
internal/web/logindist/ 内嵌登录页样式
internal/importers/     ZIP 与受控目录导入、包安全限制
internal/github/        公开 GitHub 固定提交导入
internal/backup/        备份格式、校验、加密与解密
internal/store/snapshot.go 迁移前内部快照
frontend/               React 19 + Vite 管理台源码
docs/                   规格、部署、升级、MCP 与验证说明
tests/                  真实应用集成测试
scripts/                相邻镜像升级/回退与验证工具
.agents/skills/         项目级 Codex 技能（ui-ux-pro-max、verify-skill-web 等）
```

## 发布

推送 `v*` 标签会触发 `.github/workflows/ci.yml` 的完整流水线：前端构建 → Go 测试 → `go vet` → 二进制构建 → 非 root/只读根文件系统镜像烟测 → 相邻版本镜像升级与回退验证 → 多架构镜像（`linux/amd64`, `linux/arm64`）推送到 GHCR 并生成 provenance 证明。

```sh
git tag -a v0.3.2 -m 'Skill Vault v0.3.2'
git push origin v0.3.2
```

发布产物：

```text
ghcr.io/jingyuan9527/private-skill-hub:v0.3.2
ghcr.io/jingyuan9527/private-skill-hub:latest
ghcr.io/jingyuan9527/private-skill-hub:sha-<full-commit>
```

## 文档

- [docs/spec.md](docs/spec.md) — 第一版产品规格与验收条件
- [docs/mcp.md](docs/mcp.md) — MCP 端点、认证、协议、18 个工具、限制与客户端示例
- [docs/deployment.md](docs/deployment.md) — 单机 HTTPS 反向代理部署、升级与回退
- [docs/requirements-baseline.md](docs/requirements-baseline.md) — 需求基线
- [.agents/skills/verify-skill-web/SKILL.md](.agents/skills/verify-skill-web/SKILL.md) — 真实应用验证技能与特性地图

## 说明

- 本系统不执行 Skill 内的脚本、不调用模型、不提供在线 Agent 会话。
- 备份不包含管理员密码、会话、部署配置或 MCP Key；恢复不会恢复或删除 MCP Key。
- 第一版不包含多管理员/成员角色、私有 GitHub 授权、自动来源跟踪、语义搜索或对象存储。
