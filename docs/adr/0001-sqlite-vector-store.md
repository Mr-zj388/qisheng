---
status: accepted
---

# 向量存储：自己实现 VectorStore，数据存 SQLite

LangChainGo 现成支持的向量库（pgvector、Qdrant、Chroma、Milvus 等）都需要单独运行数据库或使用云服务。我们自己实现 `VectorStore` 接口，把向量和文档、章节、块存在同一个 SQLite 文件里，在内存中做精确检索。理由有三点：

- 删除、更新文档，以及切换向量化模型，都能在一个事务里同时改动元数据和向量，不需要处理两套存储之间的一致性。
- 备份和迁移只需要复制一个文件。
- 个人知识库在 10 万块以内，精确检索只需毫秒级，召回率为 100%。

## Considered Options

- **PostgreSQL + pgvector（Docker）**：有现成实现。把全部数据迁到 Postgres 也能保证一致性，但要多运维一个数据库服务，数据也不再是单个文件。
- **Qdrant、Chroma 等专用向量库**：元数据留在 SQLite、向量放在另一个服务，删除文档时可能出现一边成功一边失败，需要额外的补偿机制。
- **HNSW 近似索引**：在当前规模下只会增加内存占用和构建成本，还会降低召回率。索引已经抽象成接口，规模变大后用 benchmark 对比再决定是否替换。
