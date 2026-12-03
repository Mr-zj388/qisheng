---
status: accepted
---

# 前端接口的类型在 proto 中定义，由 buf 生成 TypeScript

每个插件除了 gRPC 契约，还要提供 HTTP 接口，前端再手写 `*.api.ts` 和类型，三处靠人工保持一致。参照 Codex 的 app-server 协议（协议类型只在 Rust 中定义一次，由工具生成 TypeScript 类型和 JSON Schema，客户端只写很薄的传输层）：HTTP 接口的请求和响应消息、SSE 事件的数据都在插件的 proto 包中定义，与 gRPC 契约同一份来源；`task gen` 由 buf 同时生成 Go 代码和 TypeScript 类型，JSON 按 protojson 编码。路径、响应体 `{ code, message, data }` 和 SSE 的约定保持不变，`data` 就是对应的响应消息。

## Considered Options

- **改用 Connect 或 grpc-gateway 生成整套 HTTP 接口和客户端**：要写的代码最少，但路径和错误响应都要改成它们的格式，与现有的接口约定和 `server` 插件的统一错误处理冲突。
- **继续手写**：每个接口都要在三处保持一致，迟早会不同步。

## Consequences

- 生成的 TypeScript 类型放在 `gen/ts/proto/<插件>/v1/`，公共类型在 `gen/ts/proto/common/v1/`。Buf 清理生成目录时，保留工作区包 `gen/ts/package.json`。前端插件包通过 `@qisheng/proto/<插件>/v1/<文件>_pb` 和 `@qisheng/proto/common/v1/<文件>_pb` 导入自己插件和公共的生成类型。`*.api.ts` 只写请求封装，接口类型由 proto 生成。
- `buf breaking` 同样覆盖前端接口，接口的不兼容修改在提交前就会被发现。
