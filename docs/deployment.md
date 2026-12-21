# 单机部署（Docker Compose / docker run）

受支持的生产形态：一台 Linux 宿主机、一个应用容器、一个持久化数据卷、一个已有的 HTTPS 反向代理。容器默认不发布宿主机端口，进程以 UID/GID `65532` 运行、只读根文件系统、无 Linux capabilities。

镜像发布在公开 GHCR，无需登录即可拉取：

```text
ghcr.io/jingyuan9527/private-skill-hub:v0.2.0
```

同时提供 `linux/amd64` 与 `linux/arm64`。生产环境请固定到发布标签或不可变 digest（`@sha256:...`），不要使用会浮动的 `latest`。

两种部署方式（`docker-compose.yml` 与 `docker run`）使用同一镜像、同一组环境变量，任选其一。

## 1. 准备配置（两种方式通用）

### 1.1 管理员密码文件

在仓库之外创建密码文件，例如 `/etc/skill-hub/access-password`，内容为单行管理员密码加换行。

容器内进程以 UID/GID `65532` 运行，而 Compose 的 `file:` secret 和 `docker run -v` 都是**只读绑定挂载，会保留宿主机的属主与权限**，所以密码文件必须让 `65532` 可读（`root:root 0600` 会导致容器启动报 `SKILLS_ACCESS_PASSWORD_FILE could not be read`）：

```sh
sudo install -d -m 0750 -o root -g 65532 /etc/skill-hub
printf '%s\n' '<强密码>' | sudo tee /etc/skill-hub/access-password >/dev/null
sudo chown root:65532 /etc/skill-hub/access-password
sudo chmod 0640 /etc/skill-hub/access-password
```

该文件只在启动时读取，不会写入数据库或镜像。若宿主机启用了 rootless Docker 或 userns-remap，容器内 `65532` 对应到宿主机的身份不同，按实际映射调整属主。

### 1.2 服务器目录导入根目录（可选）

`SKILLS_IMPORT_ROOT` 指向容器内只读挂载的本地导入根目录，用于“受控服务器目录”导入：

```sh
sudo install -d -m 0755 /srv/skill-imports
```

不使用目录导入时可省略该挂载，并同步去掉 `SKILLS_IMPORT_ROOT`。

### 1.3 运维环境文件（Compose 使用）

```sh
sudo cp .env.example /etc/skill-hub/skill-hub.env
sudo chmod 0600 /etc/skill-hub/skill-hub.env
```

编辑 `/etc/skill-hub/skill-hub.env`，逐项替换示例值：

| 变量 | 必填 | 说明 |
| --- | --- | --- |
| `SKILLS_IMAGE` | Compose 必填 | 发布标签或不可变 digest，例如 `ghcr.io/jingyuan9527/private-skill-hub:v0.2.0` |
| `SKILLS_PUBLIC_BASE_URL` | 是 | 对外 HTTPS 源，例如 `https://skills.example.com`；不得带路径、查询串或账号 |
| `SKILLS_TRUSTED_PROXIES` | 是 | 反向代理 IP 或 CIDR（逗号分隔）；填容器实际看到的代理对端地址，见下文各方式说明 |
| `SKILLS_ACCESS_PASSWORD_HOST_FILE` | Compose 必填 | 宿主机管理员密码文件路径，如 `/etc/skill-hub/access-password` |
| `SKILLS_IMPORT_ROOT` | 否 | 容器内只读导入根目录，默认 `/srv/skill-imports` |
| `SKILLS_IMPORT_MAX_FILE_BYTES` | 否 | 单文件上限，默认 `10485760`（10 MiB） |
| `SKILLS_IMPORT_MAX_TOTAL_BYTES` | 否 | 单次导入总大小上限，默认 `52428800`（50 MiB） |
| `SKILLS_IMPORT_MAX_FILES` | 否 | 单次导入文件数上限，默认 `1000` |
| `SKILLS_SESSION_TTL` | 否 | 登录会话有效期（Go duration），默认 `12h` |
| `SKILLS_GITHUB_API_BASE` | 否 | 覆盖 GitHub API 基地址，仅在代理或测试场景使用 |

生产环境不要设置 `SKILLS_LOCAL_HTTP=1`：非本地 HTTP 模式强制要求 HTTPS 的 `SKILLS_PUBLIC_BASE_URL` 与 `SKILLS_TRUSTED_PROXIES`，并拒绝未经可信代理转发的请求。

## 2. 方式一：Docker Compose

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

把代理容器接入该项目的默认网络（`<项目名>_default`，项目名默认取 `docker-compose.yml` 所在目录名，可用 `docker compose ls` 查看），上游填 `http://skill-web:8080`。`SKILLS_TRUSTED_PROXIES` 填代理容器的固定 IP（推荐为代理设置静态 IP 或专用子网），或只包含受控代理的 CIDR。除非网络内每个对端都由你控制，否则不要信任整个共享网段。

**B. 代理装在宿主机上**

取消 `docker-compose.yml` 中 `ports` 两行注释，只发布到回环地址：

```yaml
    ports:
      - "127.0.0.1:8080:8080"
```

宿主机代理转发到 `http://127.0.0.1:8080`。此时容器看到的代理对端地址是 Compose 网络网关（不是 `127.0.0.1`），用下面的命令查出后填入 `SKILLS_TRUSTED_PROXIES`：

```sh
docker network inspect <项目名>_default --format '{{(index .IPAM.Config 0).Gateway}}'
```

## 3. 方式二：docker run

与 `docker-compose.yml` 等价的独立命令。镜像已内置 `USER 65532:65532`、`ENTRYPOINT ["/app/skill-web"]`、默认 `SKILLS_DATA_DIR=/data` 与 `SKILLS_LISTEN_ADDR=0.0.0.0:8080`，无需重复指定。

```sh
docker volume create skill-data

docker run -d \
  --name skill-vault \
  --restart unless-stopped \
  --read-only \
  --security-opt no-new-privileges:true \
  --cap-drop ALL \
  --tmpfs /tmp:rw,noexec,nosuid,size=16m \
  -p 127.0.0.1:8080:8080 \
  -v skill-data:/data \
  -v /srv/skill-imports:/srv/skill-imports:ro \
  -v /etc/skill-hub/access-password:/run/secrets/skills_access_password:ro \
  -e SKILLS_ACCESS_PASSWORD_FILE=/run/secrets/skills_access_password \
  -e SKILLS_PUBLIC_BASE_URL=https://skills.example.com \
  -e SKILLS_TRUSTED_PROXIES=172.17.0.1/32 \
  -e SKILLS_IMPORT_ROOT=/srv/skill-imports \
  -e SKILLS_IMPORT_MAX_FILE_BYTES=10485760 \
  -e SKILLS_IMPORT_MAX_TOTAL_BYTES=52428800 \
  -e SKILLS_IMPORT_MAX_FILES=1000 \
  ghcr.io/jingyuan9527/private-skill-hub:v0.2.0
```

要点：

- `-p 127.0.0.1:8080:8080` 只发布到宿主机回环地址，供宿主机反向代理转发。不要写成 `-p 8080:8080`，那会监听所有网卡。
- 宿主机代理访问 `127.0.0.1:8080` 时，容器看到的对端地址是 Docker 默认网桥网关（通常是 `172.17.0.1`），用下面的命令确认后填入 `SKILLS_TRUSTED_PROXIES`：

  ```sh
  docker network inspect bridge --format '{{(index .IPAM.Config 0).Gateway}}'
  ```

  如果容器改用自定义网络（`--network`），填该网络的网关；如果代理本身也是同一网络里的容器，直接把代理容器的固定 IP 或受控子网填进来，并且不要发布宿主机端口。
- 数据卷 `skill-data` 首次挂载时会继承镜像内 `/data` 的属主 `65532:65532`，可直接写入。若改用宿主机目录绑定挂载，需先 `chown 65532:65532 <目录>`。
- 密码文件必须满足 1.1 的权限要求。也可以用 `-e SKILLS_ACCESS_PASSWORD=...` 直接传密码，但值会出现在 `docker inspect` 和进程环境中，不推荐。
- 不使用目录导入时，去掉 `-v /srv/skill-imports:...` 与 `-e SKILLS_IMPORT_ROOT=...` 两行。

常用运维命令：

```sh
docker ps --filter name=skill-vault
docker logs -f skill-vault
docker inspect --format '{{json .State.Health}}' skill-vault
docker restart skill-vault
```

## 4. 反向代理要求

反向代理负责终止 TLS、保留原始 Host，并把请求转发到应用（宿主机代理转发到 `127.0.0.1:8080`；Compose 网络内的代理转发到 `http://skill-web:8080`）。必须：

- 设置 `X-Forwarded-Proto: https`。非本地 HTTP 模式下，来自可信代理但缺少该头（或值不是 `https`）的请求一律返回 403。
- 设置 `X-Forwarded-For`。应用在可信代理后按它识别真实客户端 IP（用于登录限速）。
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

   期望 `"Status":"healthy"`。镜像内置健康检查会执行 `/app/skill-web -healthcheck` 探测容器内回环地址的 `/healthz`；容器内部回环探测是唯一允许绕过可信代理限制的路径。

2. 通过反向代理确认服务可用：

   ```sh
   curl -fsS https://skills.example.com/healthz   # {"status":"ok"}
   curl -fsS https://skills.example.com/version   # 返回构建版本
   ```

3. 确认绕过代理的直连被拒绝（发布回环端口的方式）：

   ```sh
   curl -i http://127.0.0.1:8080/healthz
   ```

   期望 403：返回“仅接受受信任反向代理转发”说明 `SKILLS_TRUSTED_PROXIES` 与容器看到的对端地址不匹配；返回“必须通过 HTTPS 入口访问”说明代理没有传 `X-Forwarded-Proto: https`。

4. 浏览器打开 `https://skills.example.com/`，输入管理员密码登录，进入 `/app` 管理台。

## 6. 升级与回退

应用只做向前迁移，数据始终在 `skill-data` 卷（或你绑定的 `/data` 目录）中，升级时保持挂载。

**Compose：**修改 `/etc/skill-hub/skill-hub.env` 中的 `SKILLS_IMAGE` 为新标签或 digest，然后执行：

```sh
docker compose --env-file /etc/skill-hub/skill-hub.env up -d
```

**docker run：**拉取新镜像，删除旧容器（数据在命名卷中不受影响），用新镜像标签重新执行第 3 节的 `docker run`：

```sh
docker pull ghcr.io/jingyuan9527/private-skill-hub:v0.3.0
docker rm -f skill-vault
# 重新执行 docker run，仅替换最后的镜像标签
```

迁移前，应用会在数据卷的 `internal-snapshots/pre-migration-<from>-to-<to>-<id>/` 下为 SQLite 数据库和完整 `files` 目录创建内部快照并校验；快照写入并校验通过后才会迁移，快照或迁移失败时进程不会开始监听。成功迁移不会删除任何内容，内部快照会保留用于诊断，但它不能替代运维自己下载的外部备份。

不要用旧镜像启动一个 schema 比它新的数据卷：启动会直接失败，不会猜测结构。要回退到旧镜像，先通过应用自身的恢复流程把该旧版本生成的配套备份恢复到数据卷，再启动旧镜像。恢复流程会在替换现有内容前校验备份；恢复成功后，部署密码、仓库设置和登录行为保持独立，不受备份影响。

## 7. CI 与镜像仓库

`.github/workflows/ci.yml` 对每个 PR 与 main 分支推送运行测试，并构建非 root、只读根文件系统的镜像做冒烟验证；只有推送 `v*` 标签时才发布 `linux/amd64` 与 `linux/arm64` 镜像。发布标签包含版本标签与 `sha-<完整提交>`，并附带保留的 digest 与构建证明。公开 GHCR 包拉取无需仓库凭证。
