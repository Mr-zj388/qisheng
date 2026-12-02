---
status: accepted
---

# 向量化使用本地 BGE-M3，由 llama.cpp 的 llama-server 提供服务

为了让文档内容不离开本机，向量化使用本地部署的 BGE-M3。开发时模型文件放在项目的 `models/` 目录；安装版不带模型，第一次使用时按下载清单下载到数据目录。运行方式是 llama.cpp 的 llama-server 加载 Q8_0 量化的 GGUF，由工作台按需启动、空闲时卸载。选择 llama.cpp 的理由：

- 不需要 Python 环境，可以用 GPU 加速，运行时自身的开销很小。
- 提供与 OpenAI 兼容的向量化接口，LangChainGo 的 openai 客户端可以直接对接。
- 同一个工具还能运行重排模型。

代价是只能使用 BGE-M3 的稠密向量，关键词召回由 SQLite FTS5 承担。

## Considered Options

- **Python + FlagEmbedding 自建服务**：能拿到 BGE-M3 的稠密、稀疏、多向量三种输出，但要自己编写和维护一个 Python 服务，PyTorch 运行环境本身也要常驻一两 GB 内存。如果评估显示关键词召回不足，再考虑切换到这个方案，把稀疏向量作为额外的一路召回。
- **Ollama**：需要系统级安装，模型默认存放在用户目录。
- **TEI（Hugging Face Text Embeddings Inference）**：官方主要以 Docker 镜像分发，在 Windows 上使用 GPU 需要经过 WSL2。
- **云端向量化 API**：文档全文会离开本机，不符合隐私要求。
- **更小的向量化模型（如 bge-small-zh-v1.5）**：计算量小一个数量级以上，但主要面向中文，单次输入最多 512 token，检索效果明显下降。负载只在入库和提问时短暂出现，按需加载后空闲时为 0，不值得用检索质量去换。

## Consequences

- 更换向量化模型必须全量重建向量，因为不同模型的向量不能互相比较。重建期间旧向量继续提供检索，完成后再切换。
- 空闲卸载后，第一次请求要多等几秒加载模型。
- 运行时使用 llama.cpp 的 Vulkan 构建：下载小，不需要 CUDA 运行库，实测性能满足需要。如果遇到兼容问题再改用 CUDA 构建；RTX 5060 属于 Blackwell 架构，需要 CUDA 12.8 及以上版本。
