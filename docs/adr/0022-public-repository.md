---
status: accepted
---

# 仓库公开，以免费获得 `main` 的规则集保护和 CI

M0 要求合并请求的 CI 通过才能合并，但私有仓库在 GitHub Free 下不能开分支保护或规则集，Actions 也只有每月 12 美元的额度（Windows runner 约 1,200 分钟）。我们把仓库改为公开，规则集和标准 runner 都免费。公开前发现初始化提交和合并请求中的提交都带着个人邮箱，而 GitHub 会一直保留合并请求的提交引用，只改写 `main` 的历史去不掉，所以新建一个公开仓库，推送把作者改为 GitHub noreply 邮箱后的历史，再删除旧仓库。

## Considered Options

- **升级 GitHub Pro，保持私有**：每月 4 美元，Actions 额度为 18 美元。
- **保持私有免费，只靠合并脚本检查 CI**：挡不住手动合并。
- **直接公开旧仓库**：个人邮箱会随提交历史公开。

## Consequences

- 代码、文档和 issue 全部公开。密钥只存在 `secrets` 插件的数据库里，不进仓库；开启 GitHub 的密钥扫描与推送保护、Dependabot 安全告警。
- 提交一律使用 GitHub 的 noreply 邮箱；GitHub 账户开启“Keep my email addresses private”和“Block command line pushes that expose my email”。
- 旧仓库的合并请求 #1–#6 随旧仓库删除，所有提交的哈希都会改变。
