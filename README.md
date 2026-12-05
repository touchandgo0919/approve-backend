# approve-backend

Go + PostgreSQL 通用审批 API。基于线性步骤、节点条件跳过和发起时快照。核心代码按 `approval/http.go`（Handler）、`approval/service.go`（Service）、`approval/repository.go`（Repository）分层。审批能力不依赖第三方 IM；可选钉钉网页登录。

## 启动

在 PostgreSQL 依次执行 [`001_approval.sql`](migrations/001_approval.sql)、[`002_form_design.sql`](migrations/002_form_design.sql)、[`003_directory_and_node_forms.sql`](migrations/003_directory_and_node_forms.sql)、[`004_dingtalk_identity.sql`](migrations/004_dingtalk_identity.sql) 和 [`005_template_permissions.sql`](migrations/005_template_permissions.sql)，然后设置环境变量并启动。已有数据库只执行尚未应用的迁移：

```sh
export DATABASE_URL='postgres://user:password@localhost:5432/app?sslmode=disable'
export APP_AUTH_SECRET='replace-with-at-least-32-random-bytes'
export PUBLIC_BASE_URL='https://example.com'
go run ./cmd/server
```

| 变量 | 用途 |
| --- | --- |
| `DATABASE_URL` | PostgreSQL 连接串，必填 |
| `APP_AUTH_SECRET` | 用于验证主系统签发的 HS256 JWT，至少 32 字节，必填 |
| `PUBLIC_BASE_URL` | 快捷审批链接的前端站点地址；空值时返回相对路径 |
| `LISTEN_ADDR` | API 监听地址，默认 `:8080` |
| `APP_ROLES_JSON` | 可选，角色到审批人数组的静态映射 |
| `APP_FIELDS_JSON` | 可选，业务类型到条件字段白名单的静态映射 |
| `APP_DEMO_PASSWORD_SHA256` | 可选；启用独立测试管理员登录时填写随机密码的 SHA-256 十六进制摘要 |
| `APP_COOKIE_SECURE` | 测试登录 Cookie 是否仅走 HTTPS，默认 `true`；本地 HTTP 开发可设为 `false` |
| `APP_DINGTALK_CLIENT_ID`、`APP_DINGTALK_CLIENT_SECRET` | 钉钉应用凭证；只放服务端环境变量 |
| `APP_DINGTALK_CORP_ID` | 允许登录的钉钉组织 ID；登录时强制校验 |
| `APP_DINGTALK_REDIRECT_URI` | 在钉钉开发者后台登记的完整回调地址，例如 `https://approve.zhaojianing.com/dingtalk-callback.html` |

`APP_DEMO_PASSWORD_SHA256` 可在首次独立部署时作为临时管理员引导：用至少 20 字符的随机密码生成 SHA-256 十六进制摘要，登录 ID 1 管理员，绑定已核实的钉钉身份；确认退出后钉钉可以重新登录，再移除摘要并重建 API。`deploy/compose.yml` 允许留空。历史 `003` 迁移预置演示管理员、审批人及角色，正式接入前需重命名管理员、停用并替换演示审批人和角色。不要把 `.env`、CMS 钉钉密钥或数据库备份提交到 Git。

`APP_ROLES_JSON` 示例：`{"dept_manager":[{"id":1001,"name":"张主管"}]}`。现在可在 `approval_users`、`approval_roles` 和 `approval_user_roles` 中维护审批人及角色成员；数据库角色优先于静态映射。用户目录本身不提供账号密码；可用可选钉钉网页登录或免登快捷链接。生产系统可替换 `Authenticator`、`RoleResolver`，从已有身份服务读取。

## 钉钉网页登录

1. 在[钉钉开发者后台](https://open.dingtalk.com/)创建应用，取得 Client ID、Client Secret 和目标组织 Corp ID。在应用的安全设置中登记重定向 URL `https://approve.zhaojianing.com/dingtalk-callback.html`，申请个人委托权限 `Contact.User.Read`。
2. 执行 `004_dingtalk_identity.sql`，设置上述四个 `APP_DINGTALK_*` 环境变量并重启 API。四项必须同时设置；未设置时原有登录方式继续可用。
3. 已登录的审批用户点页头“绑定钉钉”并完成钉钉授权，之后可以从登录页点“钉钉登录”。管理员也可在用户管理里填写已核实的钉钉 Union ID。一个 Union ID 只允许绑定一个本地用户；未绑定或停用的用户不能通过钉钉登录。CMS 和本模块的用户目录相互独立；复用应用凭证不会自动导入 CMS 用户或权限。

如复用 EasyCRM 的钉钉应用，旧 `AppKey` 对应 `APP_DINGTALK_CLIENT_ID`，旧 `AppSecret` 对应 `APP_DINGTALK_CLIENT_SECRET`，`dingtalk.corp_id` 对应 `APP_DINGTALK_CORP_ID`。这三项在 CMS 的 `system_configs` 表中维护，应从当前运行环境安全读取，不应从历史 SQL 备份复制。审批的浏览器回调与 CMS 钉钉端内 JSAPI 免登是两种流程；仍须为审批域名登记重定向 URL 并授予用户委托权限。

## 模板权限

管理端“权限设计”控制**谁可发起**。`permission_config` 为 `{"mode":"ALL","user_ids":[],"role_codes":[]}` 或 `{"mode":"RESTRICTED","user_ids":[1001],"role_codes":["finance"]}`。指定用户与指定角色取并集，角色成员以发起时的当前目录为准；管理员始终可发起。相同业务类型先按优先级降序、ID 升序寻找当前用户有权使用的启用模板。表单列表、预览和发起提交均在服务端校验权限；停用的本地用户不能靠指定角色获得发起权限。历史模板在 `005` 迁移后默认对所有已登录用户可发起，以保持原有行为。

模板配置接口仅管理员可用；审批单详情仅管理员、发起人及相关审批人可查看。快捷审批链接本身是 48 小时有效的待办凭证，持有者可访问对应摘要并处理，请按业务数据敏感性决定是否发送。

前端的独立 [`dingtalk-login.html`](https://github.com/touchandgo0919/approve-frontend/blob/main/public/dingtalk-login.html) 发起跳转；钉钉返回 `dingtalk-callback.html?authCode=...&state=...` 后，页面立即清除地址栏参数并将授权码提交给同源 API。API 校验随机 `state`、10 分钟有效期和 Corp ID，服务端换取用户身份，按 Union ID 查本地用户并签发 8 小时登录 Cookie，最后返回发起前页面。Client Secret 和用户 Access Token 不进入 HTML；回调页面关闭 Nginx 访问日志。当前钉钉接口依据[钉钉浏览器授权流程](https://open-dingtalk.github.io/developerpedia/docs/develop/permission/token/browser/get_user_app_token_browser/)实现。

## 鉴权和快捷链接

除 `GET /api/approval/quick/:token` 及携带 `action_token` 的同意/驳回外，接口要求登录身份，可使用 Bearer JWT 或同源 HttpOnly Cookie。示例 `HMACAuth` 接受 HS256 JWT，包含数字字符串 `sub`、Unix 秒时间戳 `exp`；模板管理需要 `admin:true`。可替换 `Authenticator` 接入主系统现有 session/JWT。发起人 ID 由服务端登录态取得，不接受请求体指定。

每个待办使用密码学随机令牌。数据库 `action_token` 列仅保存 SHA-256 摘要；令牌有效期 48 小时，刷新后旧令牌立即失效，处理、跳过或撤回后令牌作废。生产环境必须使用 HTTPS。`form_data` 及已绑定附件可由链接持有者查看，配置表单时请考虑审批人的数据访问范围。

独立测试部署可设置 `APP_DEMO_PASSWORD_SHA256`，启用 `POST /api/approval/session`。提交原始测试密码后，API 签发 8 小时有效的 HttpOnly、SameSite=Lax Cookie，身份是管理员 ID 1；`GET /session` 读取当前身份，`DELETE /session` 退出。此模式只应配合高熵随机密码用于独立测试，正式接入业务时应移除该环境变量并改用主系统的 `Authenticator`。Oracle AMD-2 的部署文件见 [`deploy/`](deploy/README.md)。

## API

| 方法与路径 | 用途 |
| --- | --- |
| `GET /api/approval/forms`、`/form?biz_type=EXPENSE` | 当前启用模板的表单定义 |
| `GET /api/approval/fields?biz_type=EXPENSE` | 当前模板字段列表，兼容旧接入 |
| `POST /api/approval/preview` | 不落库预览实际节点和审批人 |
| `GET/POST /api/approval/templates` | 列表、创建模板（管理员） |
| `PUT/DELETE /api/approval/templates/:id` | 修改、停用模板（管理员；停用保留已有实例） |
| `GET/POST /api/approval/users`、`PUT /users/:id` | 用户目录及角色分配（管理员） |
| `GET/POST /api/approval/roles`、`PUT /roles/:id` | 角色目录（管理员） |
| `GET /api/approval/instances?category=FINANCE&status=PENDING&scope=all&page=1` | 分类审批列表；`scope` 支持 `all`、`mine`、`todo` |
| `POST /api/approval/start` | 创建审批实例与首节点待办 |
| `POST /api/approval/attachments` | 登录用户上传附件（multipart 字段 `file`） |
| `POST /api/approval/quick/:token/attachments` | 快捷审批人上传节点表单附件 |
| `DELETE /api/approval/attachments/:id` | 上传者删除尚未提交的附件 |
| `GET /api/approval/attachments/:id` | 下载已绑定附件；快捷页在 `X-Approval-Token` 请求头传审批令牌 |
| `POST /api/approval/approve`、`/reject` | 同意、驳回；登录态或快捷令牌 |
| `POST /api/approval/cancel` | 发起人撤回待审批实例 |
| `POST /api/approval/tasks/:id/refresh-token` | 发起人刷新链接以复制、催办 |
| `GET /api/approval/instances/:id` | 实例及审批记录 |
| `GET /api/approval/my-tasks` | 当前用户待办 |
| `GET /api/approval/quick/:token` | 免登读取待办摘要及历史 |
| `GET /api/approval/health` | 数据库就绪检查 |
| `GET/POST/DELETE /api/approval/session` | 独立测试登录、读取身份、退出 |
| `GET /api/approval/dingtalk/config` | 查询钉钉网页登录是否已配置 |
| `POST /api/approval/dingtalk/start` | 创建授权跳转与状态 Cookie；`mode=bind` 需已登录 |
| `POST /api/approval/dingtalk/callback` | 校验 `auth_code`/`state`，完成绑定或登录 |

示例模板节点：

```json
[{"step":1,"name":"主管审批","type":"OR","approver_type":"ROLE","targets":["dept_manager"],"condition_logic":"AND","conditions":[]},{"step":2,"name":"财务终审","type":"AND","approver_type":"USER","targets":[1001,1002],"condition_logic":"AND","conditions":[{"field":"amount","op":">=","value":5000}]}]
```

模板的 `form_schema` 是发起表单字段数组；节点也可设置自己的 `form_schema`，在审批人同意时填写并存入任务的 `action_data`。支持 `string`、`textarea`、`number`、`select`、`radio`、`multi_select`、`date`、`boolean`、`attachment`。每个字段有稳定的 `name`、显示用 `label` 与 `required`；选项字段使用 `options`；附件字段使用 `max_files`（1–10）和 `max_size_mb`（1–10）。例如：

```json
[{"name":"amount","label":"申请金额","type":"number","required":true},{"name":"category","label":"类别","type":"select","required":true,"options":["hardware","travel"]},{"name":"receipt","label":"票据","type":"attachment","required":true,"max_files":3,"max_size_mb":10}]
```

数字字段可在节点条件中设置 `>= 5000` 等阈值；多选字段使用 `contains` 判断选中值。多个条件由节点的 `condition_logic` 合并；满足条件时进入该节点，否则跳过，后续节点仍按顺序判断。条件只读取发起表单，在发起时决定路径；节点表单不反向改变路径。发起时固化分类、实际节点及两类表单结构，之后修改模板不会更改历史审批单。

附件单文件最高 10 MB。上传后 24 小时内须随审批单提交；未提交附件会由服务每 6 小时清理。附件字节保存在独立的 `approval_attachments` 表中，下载需要申请人、相关审批人、管理员身份或当前有效的快捷审批令牌；网页下载时令牌只放请求头，不进入 URL。

`POST /api/approval/start` 请求体：

```json
{"template_id":1,"biz_type":"EXPENSE","biz_id":42,"title":"设备报销","form_data":{"amount":6200,"category":"hardware","receipt":["<上传接口返回的附件ID>"]}}
```

条件支持 `==`、`!=`、`>`、`>=`、`<`、`<=`、`in`、多选字段专用的 `contains`。数值统一比较为 `float64`。同一业务类型按启用模板的优先级降序、ID 升序匹配；条件不满足的节点不进入快照。全部跳过时实例直接通过。或签一人通过即跳过同节点其他待办；会签需全员通过；驳回立即结束。节点表单的必填校验在同意时执行，驳回无需填写。

状态变为 `APPROVED`、`REJECTED`、`CANCELED` 时，`ApprovalCallback.OnStatusChange(ctx, tx, instance)` 在审批事务内执行，失败则整体回滚。实现时应使用传入的 `tx` 更新同一数据库中的业务单据，不要在事务内调用外部网络。`Notifier.Pending` 在提交后执行，默认空实现。

## 测试

```sh
go test ./...
go vet ./...
TEST_DATABASE_URL='postgres://user:password@localhost:5432/testdb?sslmode=disable' go test -run TestPostgresFlow -v ./approval
```

集成测试使用独立 schema，测试结束后删除该 schema。覆盖五次 SQL 迁移、或签、会签、条件阈值、必填校验、附件上传与访问控制、表单快照、用户角色、模板发起权限、钉钉身份唯一绑定、节点表单、分类列表、驳回、撤回和令牌刷新。
