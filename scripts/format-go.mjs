import { execFileSync } from "node:child_process";
import { existsSync } from "node:fs";

const mode = process.argv[2];
if (mode !== "-l" && mode !== "-w") {
  throw new Error("Go 格式工具需要 -l 或 -w");
}

// 格式化仓库源码和新增文件，避免扫描 bin 下的第三方构建副本。
const files = execFileSync(
  "git",
  [
    "ls-files",
    "-z",
    "--cached",
    "--others",
    "--exclude-standard",
    "--",
    "*.go",
  ],
  { encoding: "utf8" },
)
  .split("\0")
  .filter((file) => file && existsSync(file));
files.push("plugins/desktop/wails-patch/new_window_requested_windows.go.txt");

for (let start = 0; start < files.length; start += 100) {
  execFileSync(
    "go",
    [
      "tool",
      "-modfile=tools/go.mod",
      "goimports",
      mode,
      ...files.slice(start, start + 100),
    ],
    { stdio: "inherit" },
  );
}
