# 任务跟踪：GitHub

本仓库的任务（issue）和规格放在 GitHub Issues，所有操作都用 `gh` 命令。

## 约定

- **创建 issue**：`gh issue create --title "..." --body "..."`，多行正文用 heredoc。
- **查看 issue**：`gh issue view <编号> --comments`，需要时用 `jq` 过滤评论，并同时取回标签。
- **列出 issue**：`gh issue list --state open --json number,title,body,labels,comments --jq '[.[] | {number, title, body, labels: [.labels[].name], comments: [.comments[].body]}]'`，按需加 `--label` 和 `--state` 过滤。
- **评论**：`gh issue comment <编号> --body "..."`
- **添加或移除标签**：`gh issue edit <编号> --add-label "..."` / `--remove-label "..."`
- **关闭**：`gh issue close <编号> --comment "..."`

仓库从 `git remote -v` 推断；在仓库目录里运行 `gh` 时会自动识别。

## 合并请求是否作为需求来源（Pull requests as a triage surface）

**外部 PR 作为需求来源（PRs as a request surface）：否。** _（如果本仓库把外部 PR 当作功能请求，改成"是"；`/triage` 会读取这个开关。）_

设为"是"时，PR 与 issue 使用相同的标签和状态，对应的 `gh pr` 命令如下：

- **查看 PR**：`gh pr view <编号> --comments`，用 `gh pr diff <编号>` 看改动。
- **列出待分诊的外部 PR**：`gh pr list --state open --json number,title,body,labels,author,authorAssociation,comments`，只保留 `authorAssociation` 为 `CONTRIBUTOR`、`FIRST_TIME_CONTRIBUTOR` 或 `NONE` 的（去掉 `OWNER`、`MEMBER`、`COLLABORATOR`）。
- **评论、打标签、关闭**：`gh pr comment`、`gh pr edit --add-label` / `--remove-label`、`gh pr close`。

GitHub 的 issue 和 PR 共用一套编号，单独的 `#42` 可能是其中任意一种：先用 `gh pr view 42` 查，查不到再用 `gh issue view 42`。

## skill 说"发布到任务跟踪"（publish to the issue tracker）时

创建一个 GitHub issue。

## skill 说"取回相关的票"（fetch the relevant ticket）时

运行 `gh issue view <编号> --comments`。

## 寻路操作（Wayfinding operations）

供 `/wayfinder` 使用。**地图**（map）是一个 issue，**子票**（child）是挂在它下面的 issue。

- **地图**：一个带 `wayfinder:map` 标签的 issue，正文包含 Notes、Decisions-so-far、Fog 三部分。用 `gh issue create --label wayfinder:map` 创建。
- **子票**：以 GitHub 子 issue（sub-issue）的形式挂在地图下（用 `gh api` 调用 sub-issues 接口）。没有启用子 issue 时，在地图正文的任务列表里加上子票，并在子票正文开头写 `Part of #<地图编号>`。标签为 `wayfinder:<类型>`（`research`、`prototype`、`grilling`、`task`）。被认领后指派给负责的开发者。
- **阻塞关系**：使用 GitHub **原生的 issue 依赖**，这是标准的、在界面上可见的表示方式。添加一条依赖：`gh api --method POST repos/<owner>/<repo>/issues/<子票编号>/dependencies/blocked_by -F issue_id=<阻塞票的数据库 ID>`。数据库 ID 用 `gh api repos/<owner>/<repo>/issues/<编号> --jq .id` 取得，**不是** `#编号`，也不是 `node_id`。GitHub 在 `issue_dependencies_summary.blocked_by` 中报告仍未关闭的阻塞票数量，这就是实际的放行条件。不支持依赖时，退而在子票正文开头写一行 `Blocked by: #<编号>, #<编号>`。所有阻塞票都关闭后，这张票才解除阻塞。
- **前沿查询**：列出地图下未关闭的子票（`gh issue list --state open`，限定在地图的子 issue 或任务列表里），去掉仍有未关闭阻塞票的（`issue_dependencies_summary.blocked_by > 0`，或 `Blocked by` 行中还有未关闭的 issue）和已有指派人的，按地图中的顺序取第一张。
- **认领**：`gh issue edit <编号> --add-assignee @me`，这是会话中的第一个写操作。
- **结案**：`gh issue comment <编号> --body "<答案>"`，然后 `gh issue close <编号>`，再把一条上下文指引（要点加链接）追加到地图的 Decisions-so-far。
