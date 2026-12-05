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

PostgreSQL 不发布主机端口，数据保存在 Compose 命名卷 `approve_postgres-data`，附件字节保存在同一独立数据库的 `approval_attachments` 表中。新库依次执行 `001_approval.sql`、`002_form_design.sql`、`003_directory_and_node_forms.sql`、`004_dingtalk_identity.sql`、`005_template_permissions.sql`。注意 003 历史迁移本身会预置 ID 1 的演示管理员、四个演示审批人及两个角色；正式接入时须重命名管理员并停用演示审批人和角色。`seed_demo.sql` 只用于测试环境的演示模板。

## 部署顺序

1. 在 Cloudflare 为 `approve.zhaojianing.com` 建立指向 AMD-2 公网 IP 的 A 记录，先保持 DNS only。
2. 创建目录、上传代码构建产物，在 `/srv/approve/backend/.env` 写入随机的 `APP_DB_PASSWORD` 和 `APP_AUTH_SECRET`。仅独立演示时设置 `APP_DEMO_PASSWORD_SHA256`；正式环境可留空。
3. `docker compose -f /srv/approve/backend/compose.yml up -d postgres`，待健康后运行：

   ```sh
   docker compose -f /srv/approve/backend/compose.yml exec -T postgres psql -1 -v ON_ERROR_STOP=1 -U approval -d approval < /srv/approve/backend/current/001_approval.sql
   docker compose -f /srv/approve/backend/compose.yml exec -T postgres psql -1 -v ON_ERROR_STOP=1 -U approval -d approval < /srv/approve/backend/current/002_form_design.sql
   docker compose -f /srv/approve/backend/compose.yml exec -T postgres psql -1 -v ON_ERROR_STOP=1 -U approval -d approval < /srv/approve/backend/current/003_directory_and_node_forms.sql
   docker compose -f /srv/approve/backend/compose.yml exec -T postgres psql -1 -v ON_ERROR_STOP=1 -U approval -d approval < /srv/approve/backend/current/004_dingtalk_identity.sql
   docker compose -f /srv/approve/backend/compose.yml exec -T postgres psql -1 -v ON_ERROR_STOP=1 -U approval -d approval < /srv/approve/backend/current/005_template_permissions.sql
   docker compose -f /srv/approve/backend/compose.yml up -d --build api
   ```

4. 启用 `nginx-http.conf`，使用 Certbot webroot 为域名签发证书，然后替换为 `nginx-https.conf`。每次替换前运行 `nginx -t`，成功后才 reload。
5. 验证 `https://approve.zhaojianing.com/api/approval/health`、登录、预览、发起、复制链接、免登同意或驳回及失效页。

首次部署如果尚未接入主系统身份认证，先设置临时高熵 `APP_DEMO_PASSWORD_SHA256`（登录密码至少 20 个字符），用 ID 1 管理员进入系统，创建真实用户、重命名管理员并完成钉钉身份绑定。确认退出后可以再次用钉钉登录管理员，再从 `.env` 移除演示密码摘要并重建 API。若选择接入主系统 JWT，则由宿主提供管理员身份，先完成该接入再关闭演示密码。`003` 的预置审批人和角色只供演示，正式使用前应停用并替换，避免误发待办。测试环境需要演示模板时，单独执行 `deploy/seed_demo.sql`。

已有测试库升级时先备份数据库，仅执行尚未应用的迁移，最后替换后端和前端版本；不要反复执行非幂等迁移。`003` 会按业务类型给已有模板和实例补分类、添加用户角色目录及节点处理数据列；`005` 为已有模板补上默认的“所有登录用户可发起”，不会改动已有实例。已有实例的节点表单维持为空，新实例保存完整快照。

启用钉钉网页登录时，在 `.env` 中设置 `APP_DINGTALK_CLIENT_ID`、`APP_DINGTALK_CLIENT_SECRET`、`APP_DINGTALK_CORP_ID` 和 `APP_DINGTALK_REDIRECT_URI=https://approve.zhaojianing.com/dingtalk-callback.html`，再重建 API。钉钉开发者后台须登记完全相同的回调 URL，并授权 `Contact.User.Read`。回调静态页的 Nginx location 必须使用本仓库最新 `nginx-https.conf`，避免把 `authCode` 写入访问日志。

## 更新和回滚

前后端更新均写入新的 `releases/<commit>`，保留旧版本。先测试本地构建，再切换 `current`。后端更新前备份独立数据库：

```sh
docker compose -f /srv/approve/backend/compose.yml exec -T postgres pg_dump -U approval -d approval -Fc > /srv/approve/backend/approval-before-update.dump
```

回滚代码时将 `current` 指向保留的旧版本并重建 API 或 reload Nginx。数据库迁移不自动回滚；恢复数据库前先核对现有测试数据。
