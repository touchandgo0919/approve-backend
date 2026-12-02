# Oracle AMD-2 测试部署

本目录对应 `approve.zhaojianing.com`。审批服务与 Home/CRM 的容器、数据卷和端口分离；不要修改 `shared-postgres` 或现有 Nginx 站点。

## 目录与端口

- `/srv/approve/backend/compose.yml`：独立 PostgreSQL 18 与审批 API
- `/srv/approve/backend/.env`：数据库密码、JWT 密钥和测试密码摘要，仅 root 可读，不进 Git
- `/srv/approve/backend/releases/<commit>/`：静态 Linux API、迁移文件和 Dockerfile
- `/srv/approve/backend/current`：当前后端版本
- `/srv/approve/frontend/releases/<commit>/`：前端静态文件
- `/srv/approve/frontend/current`：当前前端版本
- `/srv/approve/acme`：Certbot HTTP 验证目录
- `127.0.0.1:8085`：仅本机可访问的 API 端口

PostgreSQL 不发布主机端口，数据保存在 Compose 命名卷 `approve_postgres-data`。迁移在新库中执行一次；`seed_demo.sql` 幂等插入一套示例模板。

## 部署顺序

1. 在 Cloudflare 为 `approve.zhaojianing.com` 建立指向 AMD-2 公网 IP 的 A 记录，先保持 DNS only。
2. 创建目录、上传代码构建产物，在 `/srv/approve/backend/.env` 写入随机的 `APP_DB_PASSWORD`、`APP_AUTH_SECRET` 和 `APP_DEMO_PASSWORD_SHA256`。测试密码的原文仅交给测试者。
3. `docker compose -f /srv/approve/backend/compose.yml up -d postgres`，待健康后运行：

   ```sh
   docker compose -f /srv/approve/backend/compose.yml exec -T postgres psql -v ON_ERROR_STOP=1 -U approval -d approval < /srv/approve/backend/current/001_approval.sql
   docker compose -f /srv/approve/backend/compose.yml exec -T postgres psql -v ON_ERROR_STOP=1 -U approval -d approval < /srv/approve/backend/current/seed_demo.sql
   docker compose -f /srv/approve/backend/compose.yml up -d --build api
   ```

4. 启用 `nginx-http.conf`，使用 Certbot webroot 为域名签发证书，然后替换为 `nginx-https.conf`。每次替换前运行 `nginx -t`，成功后才 reload。
5. 验证 `https://approve.zhaojianing.com/api/approval/health`、登录、预览、发起、复制链接、免登同意或驳回及失效页。

## 更新和回滚

前后端更新均写入新的 `releases/<commit>`，保留旧版本。先测试本地构建，再切换 `current`。后端更新前备份独立数据库：

```sh
docker compose -f /srv/approve/backend/compose.yml exec -T postgres pg_dump -U approval -d approval -Fc > /srv/approve/backend/approval-before-update.dump
```

回滚代码时将 `current` 指向保留的旧版本并重建 API 或 reload Nginx。数据库迁移不自动回滚；恢复数据库前先核对现有测试数据。
