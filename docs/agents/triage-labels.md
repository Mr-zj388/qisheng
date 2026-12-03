# 分诊标签

各个 skill 用五个固定的分诊角色来描述 issue 所处的阶段。本文件把这些角色对应到本仓库实际使用的标签。

| mattpocock/skills 中的角色 | 本仓库的标签 | 含义 |
| --- | --- | --- |
| `needs-triage` | `待分诊` | 等维护者评估 |
| `needs-info` | `待补充信息` | 等提出者补充信息 |
| `ready-for-agent` | `待 Agent 处理` | 已经写清楚，可以交给无人值守的 Agent 完成 |
| `ready-for-human` | `待人工处理` | 需要人来实现 |
| `wontfix` | `不处理` | 不会处理 |

skill 提到某个角色时（例如"打上可以交给 Agent 的分诊标签"），使用表中对应的标签。标签名里有空格，命令中要加引号，例如 `gh issue edit 12 --add-label "待 Agent 处理"`。

想换用别的标签名时，直接修改中间一列。
