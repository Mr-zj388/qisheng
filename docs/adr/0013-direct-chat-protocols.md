---
status: accepted
---

# 对话调用由提供方插件直接实现，LangChainGo 只用于向量化和 VectorStore

需求原本规定用 LangChainGo 调用模型。核实 v0.1.15（2026-10-05 发布）的源码后发现，它在对话调用的关键路径上有缺口：Anthropic 的流式处理不接收 `signature_delta`，流式拿到的思考块没有签名，在"思考 + 工具调用"的循环中回传会被拒绝；兼容 OpenAI 接口的流式工具调用不看分片的 `index`，参数一律拼到最后一个调用上，遇到交错输出或每个分片都重复 `type` 字段的服务会拼错；不支持 OpenAI 的 Responses API，拿不到推理模型的加密推理内容。对话调用是产品最核心的路径，所以由提供方插件直接实现各家的流式协议——Codex 也是直接用 HTTP 和 SSE 解析实现模型客户端，不依赖任何框架。LangChainGo 继续用于向量化（`llamacpp` 提供方经它的 openai 客户端调用 llama-server）和知识库的 `VectorStore` 接口。

## Considered Options

- **给上游提修复，合并前用 fork**：约束不变，但核心路径受制于上游的节奏。
- **完全使用 LangChainGo**：Anthropic 模型不能在流式输出时同时使用思考和工具，部分兼容服务的并行工具调用可能出错。

## Consequences

- `openai` 提供方按服务配置接口类型（类似 Codex 的 `wire_api`）：Chat Completions 用于大多数兼容服务，Responses 用于 OpenAI 自己的推理模型。其他协议（如 Anthropic）由各自的提供方插件实现。
- 核实中发现的问题报告给上游。以后上游补齐时可以重新评估，提供方插件对外的契约不受影响。
