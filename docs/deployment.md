# 单机部署（Docker Compose / docker run）

受支持的生产形态：一台 Linux 宿主机、一个应用容器、一个持久化数据卷、一个已有的 HTTPS 反向代理。容器不发布宿主机端口，进程以 UID/GID `65532` 运行。

镜像发布在公开 GHCR，无需登录即可拉取：

```text
ghcr.io/jingyuan9527/private-skill-hub:v0.3.1
```

同时提供 `linux/amd64` 与 `linux/arm64`。发布流水线会同步更新 `latest` 标签，方便快速跟进最新版；生产环境仍建议固定到发布标签或不可变 digest（`@sha256:...`），避免一次 `docker pull` 就跨版本升级。

两种部署方式共用镜像内置默认值：监听 `0.0.0.0:8080`、数据目录 `/data`、导入根目录 `/srv/skill-imports`、密码文件默认路径 `/run/secrets/skills_access_password`、健康检查与非 root 用户 `65532:65532`。只有与环境相关的少数项需要按部署环境给出。

## 1. 准备配置

### 1.1 管理员密码文件

Compose 与加固版 `docker run` 使用密码文件（最简 `docker run` 也可以直接用 `SKILLS_ACCESS_PASSWORD` 环境变量，见 3.1）。在仓库之外创建密码文件，例如 `/etc/skill-hub/access-password`，内容为单行管理员密码加换行。

容器内进程以 UID/GID `65532` 运行，而 Compose 的 `file:` secret 和 `docker run -v` 都是**只读绑定挂载，会保留宿主机的属主与权限**，所以密码文件必须让 `65532` 可读（`root:root 0600` 会导致容器启动报 `SKILLS_ACCESS_PASSWORD_FILE "/run/secrets/skills_access_password" could not be read`）：

```sh
sudo install -d -m 0750 -o root -g 65532 /etc/skill-hub
printf '%s\n' '<强密码>' | sudo tee /etc/skill-hub/access-password >/dev/null
sudo chown root:65532 /etc/skill-hub/access-password
sudo chmod 0640 /etc/skill-hub/access-password
```

该文件只在启动时读取，不会写入数据库或镜像。挂载到 `/run/secrets/skills_access_password` 即可：镜像已默认 `SKILLS_ACCESS_PASSWORD_FILE` 指向该路径，不需要额外设置环境变量。若宿主机启用了 rootless Docker 或 userns-remap，容器内 `65532` 对应到宿主机的身份不同，按实际映射调整属主。

### 1.2 服务器目录导入根目录（可选）

镜像已默认 `SKILLS_IMPORT_ROOT=/srv/skill-imports` 并创建了空目录。需要“受控服务器目录”导入时，把宿主机目录只读挂载到该路径即可；不使用时无需挂载，功能为空列表。

```sh
sudo install -d -m 0755 /srv/skill-imports
# docker run 追加：-v /srv/skill-imports:/srv/skill-imports:ro
# Compose 默认已把 ${SKILLS_IMPORT_HOST_ROOT:-/srv/skill-imports} 只读挂载到该路径
```

想换容器内路径时再覆盖 `SKILLS_IMPORT_ROOT`。

### 1.3 运维环境文件（Compose 使用）

```sh
sudo cp .env.example /etc/skill-hub/skill-hub.env
sudo chmod 0600 /etc/skill-hub/skill-hub.env
```

编辑 `/etc/skill-hub/skill-hub.env`，逐项替换示例值：

| 变量 | 必填 | 说明 |
| --- | --- | --- |
| `SKILLS_IMAGE` | Compose 必填 | 发布标签或不可变 digest，例如 `ghcr.io/jingyuan9527/private-skill-hub:v0.3.1` |
| `SKILLS_PUBLIC_BASE_URL` | 否 | 对外 HTTPS 源，例如 `https://skills.example.com`；不得带路径、查询串或账号。不填时按反向代理传入的 Host 与 `X-Forwarded-Proto` 生成分享链接 |
| `SKILLS_TRUSTED_PROXIES` | 否 | 反向代理 IP 或 CIDR（逗号分隔），填容器实际看到的代理对端地址；不填时不校验转发来源，填写后其他来源一律 403 |
| `SKILLS_ACCESS_PASSWORD_HOST_FILE` | Compose 必填 | 宿主机管理员密码文件路径，如 `/etc/skill-hub/access-password` |
| `SKILLS_IMPORT_ROOT` | 否 | 容器内只读导入根目录，默认 `/srv/skill-imports` |
| `SKILLS_IMPORT_MAX_FILE_BYTES` | 否 | 单文件上限，默认 `10485760`（10 MiB） |
| `SKILLS_IMPORT_MAX_TOTAL_BYTES` | 否 | 单次导入总大小上限，默认 `52428800`（50 MiB） |
| `SKILLS_IMPORT_MAX_FILES` | 否 | 单次导入文件数上限，默认 `1000` |
| `SKILLS_SESSION_TTL` | 否 | 登录会话有效期（Go duration），默认 `12h` |
| `SKILLS_GITHUB_API_BASE` | 否 | 覆盖 GitHub API 基地址，仅在代理或测试场景使用 |

这些变量同样适用于 `docker run -e`；镜像内置的默认值见第 3 节。生产环境不要设置 `SKILLS_LOCAL_HTTP=1`：非本地 HTTP 模式要求所有非回环健康检查请求携带 `X-Forwarded-Proto: https`，否则返回 403 “必须通过 HTTPS 入口访问”。`SKILLS_PUBLIC_BASE_URL` 与 `SKILLS_TRUSTED_PROXIES` 均为可选；后者配置后只承认来自指定代理地址的转发。

## 2. 方式一：Docker Compose（推荐长期运行）

Compose 文件为仓库根目录的 `docker-compose.yml`，默认行为与安全约束都写在其中：只读根文件系统、`no-new-privileges`、丢弃全部 capabilities、`/tmp` 仅 16 MiB tmpfs、`/data` 使用命名卷 `skill-data`、导入目录只读挂载、不发布宿主机端口（仅 `expose: 8080`）。

```sh
# 在仓库根目录执行
docker compose --env-file /etc/skill-hub/skill-hub.env up -d
```

常用运维命令：

```sh
docker compose --env-file /etc/skill-hub/skill-hub.env ps
docker compose --env-file /etc/skill-hub/skill-hub.env logs -f
docker compose --env-file /etc/skill-hub/skill-hub.env up -d --force-recreate
docker compose --env-file /etc/skill-hub/skill-hub.env down   # 不加 -v 不会删除数据卷
```

### 反向代理如何接入

Compose 默认不发布宿主机端口，已有反向代理按下面两种方式之一接入：

**A. 代理本身是容器，加入同一个 Compose 网络**

把代理容器接入该项目的默认网络（`<项目名>_default`，项目名默认取 `docker-compose.yml` 所在目录名，可用 `docker compose ls` 查看），上游填 `http://skill-web:8080`。`SKILLS_TRUSTED_PROXIES` 可选；如果网络内还有不受控的容器，建议填代理容器的固定 IP（或只包含受控代理的 CIDR），设置后只承认这些来源的转发头。

**B. 代理装在宿主机上**

取消 `docker-compose.yml` 中 `ports` 两行注释，只发布到回环地址：

```yaml
    ports:
      - "127.0.0.1:8080:8080"
```

宿主机代理转发到 `http://127.0.0.1:8080`。`SKILLS_TRUSTED_PROXIES` 可选；想启用来源校验时，填容器实际看到的代理对端地址——Compose 网络网关（不是 `127.0.0.1`），用下面的命令查出：

```sh
docker network inspect <项目名>_default --format '{{(index .IPAM.Config 0).Gateway}}'
```

## 3. 方式二：docker run

镜像已内置以下默认值，命令行里不需要重复指定，按需用 `-e` 覆盖即可：

| 配置 | 镜像默认值 | 说明 |
| --- | --- | --- |
| 监听地址 `SKILLS_LISTEN_ADDR` | `0.0.0.0:8080` | 容器内端口，用 `-p` 按需发布 |
| 数据目录 `SKILLS_DATA_DIR` | `/data` | 挂载命名卷或宿主机目录持久化 |
| 导入根目录 `SKILLS_IMPORT_ROOT` | `/srv/skill-imports` | 挂载宿主机目录后即可用于目录导入 |
| 密码文件 `SKILLS_ACCESS_PASSWORD_FILE` | `/run/secrets/skills_access_password` | 挂载密码文件到该路径即可；`SKILLS_ACCESS_PASSWORD` 优先级更高 |
| 导入限制 | 10 MiB / 50 MiB / 1000 个 | 用 `SKILLS_IMPORT_MAX_FILE_BYTES`、`SKILLS_IMPORT_MAX_TOTAL_BYTES`、`SKILLS_IMPORT_MAX_FILES` 覆盖 |
| 会话有效期 `SKILLS_SESSION_TTL` | `12h` | Go duration 格式 |
| 运行用户 / 健康检查 | `65532:65532` / `/app/skill-web -healthcheck` | 镜像内置，无需传参 |

除去必须的命名卷和端口映射，真正必填的环境变量只有 1 个：**管理员密码**。`SKILLS_PUBLIC_BASE_URL` 与 `SKILLS_TRUSTED_PROXIES` 默认留空即可运行，作用见 3.1。

### 3.1 最简命令（先跑通）

```sh
docker volume create skill-data

docker run -d --name skill-vault --restart unless-stopped \
  -p 127.0.0.1:8080:8080 \
  -v skill-data:/data \
  -e SKILLS_ACCESS_PASSWORD='换成你的强密码' \
  ghcr.io/jingyuan9527/private-skill-hub:v0.3.1
```

- `-p 127.0.0.1:8080:8080` 只发布到宿主机回环地址，供宿主机反向代理转发。不要写成 `-p 8080:8080`，那会监听所有网卡；默认不校验转发来源，端口暴露面就是访问边界。
- 反向代理必须设置 `X-Forwarded-Proto: https`，否则应用返回 403“必须通过 HTTPS 入口访问”。这是默认模式下唯一强制的请求头。
- `SKILLS_ACCESS_PASSWORD` 的值会出现在 `docker inspect` 和进程环境中，适合先跑通；长期运行请用 3.2 的密码文件方式。
- 可选 `SKILLS_TRUSTED_PROXIES`：填容器实际看到的反向代理对端地址，填写后只接受这些来源的转发，其他直连返回 403“仅接受受信任反向代理转发”。宿主机代理经 `127.0.0.1:8080` 转发且使用默认 Docker 网桥时，通常是网桥网关 `172.17.0.1/32`，用下面的命令确认：

  ```sh
  docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}'
  ```

  容器改用自定义网络（`--network`）时填该网络的网关；代理本身也是同网络容器时，填代理容器的固定 IP 或受控 CIDR。
- 可选 `SKILLS_PUBLIC_BASE_URL`：设置后固定分享链接与安装清单中的对外 HTTPS 源（例如 `https://skills.example.com`）；不填时按反向代理传入的 `Host` 与 `X-Forwarded-Proto` 推导。
- 服务器目录导入：追加 `-v /srv/skill-imports:/srv/skill-imports:ro` 即可，默认导入根目录已是 `/srv/skill-imports`；想改容器内路径再加 `-e SKILLS_IMPORT_ROOT=/新路径`。
- 其余默认值按需覆盖，例如 `-e SKILLS_SESSION_TTL=24h`、`-e SKILLS_IMPORT_MAX_FILE_BYTES=20971520`。
- 数据卷 `skill-data` 首次挂载时会继承镜像内 `/data` 的属主 `65532:65532`；若改用宿主机目录绑定挂载，先 `chown 65532:65532 <目录>`。
- 最简版省略了容器运行时加固参数（只读根文件系统、丢弃 capabilities 等），镜像仍以非 root 运行。长期公网部署建议用 3.2 加固版或第 2 节 Compose。

### 3.2 生产加固版（推荐长期运行）

```sh
docker volume create skill-data

docker run -d --name skill-vault \
  --restart unless-stopped \
  --read-only \
  --security-opt no-new-privileges:true \
  --cap-drop ALL \
  --tmpfs /tmp:rw,noexec,nosuid,size=16m \
  -p 127.0.0.1:8080:8080 \
  -v skill-data:/data \
  -v /etc/skill-hub/access-password:/run/secrets/skills_access_password:ro \
  ghcr.io/jingyuan9527/private-skill-hub:v0.3.1
```

- 密码文件按 1.1 准备；挂载到默认路径 `/run/secrets/skills_access_password` 即可，无需再传 `-e SKILLS_ACCESS_PASSWORD_FILE`；换宿主机路径只改 `-v` 左侧。
- 只读根文件系统下 `/tmp` 需要可写（应用导入、备份上传会使用临时文件），`--tmpfs /tmp:...` 那行不要删。
- 需要服务器目录导入时追加 `-v /srv/skill-imports:/srv/skill-imports:ro`，默认导入根目录已内置。
- 端口映射、可选变量与数据卷说明同 3.1；需要限制转发来源或固定公开域名时，再追加 `-e SKILLS_TRUSTED_PROXIES=...` 或 `-e SKILLS_PUBLIC_BASE_URL=...`。

### 3.3 常用运维命令

```sh
docker ps --filter name=skill-vault
docker logs -f skill-vault
docker inspect --format '{{json .State.Health}}' skill-vault
docker restart skill-vault
```

## 4. 反向代理要求

反向代理负责终止 TLS、保留原始 Host，并把请求转发到应用（宿主机代理转发到 `127.0.0.1:8080`；Compose 网络内的代理转发到 `http://skill-web:8080`）。必须：

- 设置 `X-Forwarded-Proto: https`。非本地 HTTP 模式下，除容器内回环健康检查外，缺少该头（或值不是 `https`）的请求一律返回 403。
- 设置 `X-Forwarded-For`。应用按它识别真实客户端 IP（用于登录限速）。未设置 `SKILLS_TRUSTED_PROXIES` 时所有来源的该头都会被采信；设置后只采信来自可信代理的请求。
- 放宽请求体上限。应用导入接口单次请求上限 64 MiB、页面恢复备份上限 512 MiB + 1 MiB；Nginx 默认 `client_max_body_size 1m` 会导致导入和恢复返回 413。至少按导入上限放大，需要在页面恢复大备份时至少 `513m`（示例取 `520m`）。

Nginx 示例：

```nginx
server {
    listen 443 ssl;
    server_name skills.example.com;

    ssl_certificate     /etc/letsencrypt/live/skills.example.com/fullchain.pem;
    ssl_certificate_key /etc/letsencrypt/live/skills.example.com/privkey.pem;

    client_max_body_size 520m;

    location / {
        # Compose 网络内的代理改为 http://skill-web:8080
        proxy_pass http://127.0.0.1:8080;
        proxy_http_version 1.1;
        proxy_set_header Host $host;
        proxy_set_header X-Forwarded-Proto https;
        proxy_set_header X-Forwarded-For $proxy_add_x_forwarded_for;
        proxy_set_header X-Real-IP $remote_addr;
    }
}
```

## 5. 验证

1. 查看容器健康状态：

   ```sh
   docker inspect --format '{{json .State.Health}}' <容器名>
   ```

   期望 `"Status":"healthy"`。镜像内置健康检查会执行 `/app/skill-web -healthcheck` 探测容器内回环地址的 `/healthz`；容器内部回环探测不受 HTTPS 入口校验限制。

2. 通过反向代理确认服务可用：

   ```sh
   curl -fsS https://skills.example.com/healthz   # {"status":"ok"}
   curl -fsS https://skills.example.com/version   # 返回构建版本
   ```

3. 确认绕过代理的直连被拒绝（发布回环端口的方式）：

   ```sh
   curl -i http://127.0.0.1:8080/healthz
   ```

   期望 403：未带 `X-Forwarded-Proto` 时返回“必须通过 HTTPS 入口访问”；设置了 `SKILLS_TRUSTED_PROXIES` 且对端不匹配时返回“仅接受受信任反向代理转发”。

4. 浏览器打开 `https://skills.example.com/`，输入管理员密码登录，进入 `/app` 管理台。

## 6. 升级与回退

应用只做向前迁移，数据始终在 `skill-data` 卷（或你绑定的 `/data` 目录）中，升级时保持挂载。

**Compose：**修改 `/etc/skill-hub/skill-hub.env` 中的 `SKILLS_IMAGE` 为新标签或 digest，然后执行：

```sh
docker compose --env-file /etc/skill-hub/skill-hub.env up -d
```

**docker run：**拉取新镜像，删除旧容器（数据在命名卷中不受影响），用新镜像标签重新执行原来的命令（3.1 最简版或 3.2 加固版）：

```sh
# 将 <tag> 替换为目标发布标签（当前最新为 v0.3.1）或不可变 digest
docker pull ghcr.io/jingyuan9527/private-skill-hub:<tag>
docker rm -f skill-vault
# 重新执行 docker run，仅替换最后的镜像标签
```

迁移前，应用会在数据卷的 `internal-snapshots/pre-migration-<from>-to-<to>-<id>/` 下为 SQLite 数据库和完整 `files` 目录创建内部快照并校验；快照写入并校验通过后才会迁移，快照或迁移失败时进程不会开始监听。成功迁移不会删除任何内容，内部快照会保留用于诊断，但它不能替代运维自己下载的外部备份。

不要用旧镜像启动一个 schema 比它新的数据卷：启动会直接失败，不会猜测结构。要回退到旧镜像，先通过应用自身的恢复流程把该旧版本生成的配套备份恢复到数据卷，再启动旧镜像。恢复流程会在替换现有内容前校验备份；恢复成功后，部署密码、仓库设置和登录行为保持独立，不受备份影响。

## 7. CI 与镜像仓库

`.github/workflows/ci.yml` 对每个 PR 与 main 分支推送运行测试，并构建非 root、只读根文件系统的镜像做冒烟验证；只有推送 `v*` 标签时才发布 `linux/amd64` 与 `linux/arm64` 镜像。发布标签包含版本标签与 `sha-<完整提交>`，并附带保留的 digest 与构建证明。公开 GHCR 包拉取无需仓库凭证。
