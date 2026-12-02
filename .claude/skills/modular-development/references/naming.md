# 命名规则

新建或重命名文件、函数、类型、接口字段、数据库表与列时使用。前端、后端、接口和数据库共用同一套业务名词与层后缀；项目已有命名约定时沿用，并在 `docs/conventions.md` 中写明。

下文的占位符在使用时替换为实际业务名词：`<module>` 为模块名，复数、小写，与目录同名；`<Entity>`、`<Entities>` 为实体名单数、复数的大驼峰写法；`<entity>` 为单数小驼峰；`<ENTITY>` 为单数大写下划线；`<Field>` 为字段名。

## 1. 业务名词：一个概念一个词

- 每个业务概念全项目只用一个英文名词，前端、后端、接口字段和数据库保持一致；近义词只选其一，如 `user` 与 `member`、`category` 与 `type` 不混用。
- 模块目录用复数（`<module>`），类型用单数（`<Entity>`）。
- 新出现的业务名词在 `docs/architecture.md` 的业务模块说明中写明中文含义。

## 2. 文件与目录

层后缀只在本节定义，其他文档引用这里。分层文件命名为 `<module>.<后缀>.<扩展名>`：

| 层 | 后缀 |
| --- | --- |
| 入口层 | `controller` |
| 管理层 | `service` |
| 执行层 | `rules` |
| 数据访问层 | `repository`（数据库）、`api`（调用 HTTP 接口） |
| 类型与常量 | `types` |
| 错误定义 | `errors` |
| 公开入口 | `index` |

框架有强约定时按框架约定：前端入口层是页面组件，前端管理层沿用 Vue 组合式函数、React Hook 的 `use` 前缀；Python 的入口层沿用 FastAPI 习惯写作 `router`，Go 写作 `handler`。各技术栈的写法：

| 层 | TypeScript / Node | Java / Spring Boot | Python / FastAPI | Go | 前端 Vue / React |
| --- | --- | --- | --- | --- | --- |
| 入口层 | `<module>.controller.ts` | `<Entity>Controller` | `<module>/router.py` | `<module>/handler.go` | 页面组件，见下表 |
| 管理层 | `<module>.service.ts` | `<Entity>Service` | `<module>/service.py` | `<module>/service.go` | `use<Entities>.ts` |
| 执行层 | `<module>.rules.ts` | `<Entity>Rules` | `<module>/rules.py` | `<module>/rules.go` | `<module>.rules.ts` |
| 数据访问层 | `<module>.repository.ts`、`<module>.api.ts` | `<Entity>Repository` | `<module>/repository.py` | `<module>/repository.go` | `<module>.api.ts` |
| 类型与错误 | `<module>.types.ts`、`<module>.errors.ts` | `dto/`、`<Entity>Errors` | `<module>/schemas.py`、`<module>/errors.py` | `<module>/types.go`、`<module>/errors.go` | `<module>.types.ts` |
| 公开入口 | `index.ts` | 对外类设为 `public`，其余包内可见 | `<module>/__init__.py` | 首字母大写的导出标识符 | `index.ts` |

同一层按功能点拆成多个文件时，功能点放在模块名与后缀之间：`<module>.<功能点>.service.ts`。

| 对象 | 规则 | 写法 |
| --- | --- | --- |
| 目录 | 小写，多个单词用短横线连接 | `<module>/` |
| 界面组件 | 大驼峰，以单数实体名开头 | `<Entity>Form.vue`、`<Entity>Table.vue` |
| 页面组件 | 大驼峰，以 `Page` 结尾，体现页面用途 | `<Entity>ListPage.vue`、`<Entity>DetailPage.vue` |
| 公共界面组件 | 大驼峰，以 `App` 开头 | `AppButton.vue`、`AppDialog.vue` |
| 框架层与工具层文件 | 小写短横线，按能力命名 | `http-client.ts`、`date-format.ts` |
| 测试文件 | 被测文件名加 `.test` | `<module>.rules.test.ts` |

React 项目的组件扩展名为 `.tsx`。

## 3. 函数：一个操作一个名字

同一个业务操作从前端到后端使用同一个函数名，搜索这个名字就能找到整条调用链。以新增为例：前端管理层 `create<Entity>` → 前端数据访问层 `create<Entity>` → 后端入口层 `create<Entity>` → 后端管理层 `create<Entity>` → 后端数据访问层 `insert<Entity>`。

| 操作 | 入口层、管理层与前端各层 | 后端数据访问层 |
| --- | --- | --- |
| 查询单个 | `get<Entity>`，查不到时抛出 NOT_FOUND | `find<Entity>By<Field>`，查不到时返回空 |
| 查询列表或分页 | `list<Entities>` | `find<Entities>` |
| 统计数量 | `count<Entities>` | `count<Entities>` |
| 新增 | `create<Entity>` | `insert<Entity>` |
| 修改 | `update<Entity>` | `update<Entity>` |
| 删除 | `delete<Entity>` | `delete<Entity>` |
| 业务动作 | 业务动词加实体名，如 `approve<Entity>`、`cancel<Entity>` | 按实际写入命名，如 `update<Entity>Status` |

执行层按规则的性质命名：计算用 `calculate`，校验不通过时抛错用 `assert`，判断用 `is`、`has`、`can`，返回状态变化后的新对象用 `apply`。

层间调用用命名空间导入，名称为单数实体名加层名，避免与本层的同名函数冲突：`import * as <entity>Service from './<module>.service'`。

## 4. 标识符

| 对象 | 规则 | 写法 |
| --- | --- | --- |
| 类型、接口、类、组件 | 大驼峰，不加 `I` 等前缀 | `<Entity>`、`Create<Entity>Input` |
| 函数、变量、参数 | 小驼峰 | `<entity>Id` |
| 常量 | 大写下划线 | `MAX_RETRY_COUNT` |
| 布尔变量与函数 | `is`、`has`、`can` 开头；组件的布尔属性沿用 HTML 习惯用形容词 | `isActive`、`canEdit`；`disabled` |
| 组合式函数、Hook | `use` 加模块名 | `use<Entities>` |
| 组件事件 | 动词开头的小驼峰，模板中写成短横线 | `change<Field>` → `@change-<field>` |
| 事件处理函数 | `on` 加事件名 | `onSubmit`、`onChange<Field>` |
| 数值字段 | 带单位后缀 | `amountCents`、`timeoutMs`、`sizeBytes` |
| 时间字段 | 以 `At` 结尾 | `createdAt`、`updatedAt` |

## 5. 接口与存储

| 对象 | 规则 | 写法 |
| --- | --- | --- |
| URL 路径 | 小写，多个单词用短横线连接 | `/<module>/{id}` |
| 查询参数、JSON 字段 | 小驼峰 | `pageSize`、`createdAt` |
| 枚举值 | 大写下划线，与常量键同名 | `<ENTITY>_STATUS.ACTIVE = 'ACTIVE'` |
| 错误码 | 大写下划线，以实体名开头 | `<ENTITY>_NOT_FOUND`、`<ENTITY>_<原因>` |
| 数据库表 | 小写下划线，复数 | `users`、`user_profiles` |
| 数据库列 | 小写下划线；外键为单数表名加 `_id`，时间以 `_at` 结尾，布尔以 `is_` 开头 | `user_id`、`created_at`、`is_active` |
| 环境变量 | 大写下划线；前端按构建工具要求加前缀 | `DATABASE_URL`、`VITE_<NAME>` |
| CSS 类名 | BEM：块与元素用 `__` 连接，修饰用 `--` | `<block>__<element>--<modifier>` |

数据库列与 JSON 字段之间的小写下划线 ↔ 小驼峰转换只在数据访问层完成。
