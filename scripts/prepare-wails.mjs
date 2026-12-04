import { execFileSync } from "node:child_process";
import {
  chmodSync,
  copyFileSync,
  cpSync,
  existsSync,
  mkdirSync,
  readFileSync,
  writeFileSync,
} from "node:fs";
import { join, resolve } from "node:path";

const version = "v3.1.0";
const modulePath = "github.com/wailsapp/wails/v3";
const info = JSON.parse(
  execFileSync("go", ["mod", "download", "-json", modulePath], {
    encoding: "utf8",
  }),
);
if (info.Version !== version || !info.Dir) {
  throw new Error(`WebView2 新窗口补丁需要 Wails ${version}`);
}

const output = "bin/.wails-build";
const dependency = join(output, `wails-${version}`);
const copied = join(output, `copied-${version}`);
if (!existsSync(copied)) {
  mkdirSync(output, { recursive: true });
  cpSync(info.Dir, dependency, { recursive: true });
  writeFileSync(copied, "");
}

function patch(path, anchor, replacement) {
  const source = readFileSync(join(info.Dir, path), "utf8");
  const start = source.indexOf(anchor);
  if (start === -1 || source.indexOf(anchor, start + anchor.length) !== -1) {
    throw new Error(`Wails ${version} 的补丁位置有变化：${path}`);
  }
  const target = join(dependency, path);
  // Go 模块缓存的文件在 Windows 上以只读属性复制，解锁本地副本。
  chmodSync(target, 0o644);
  writeFileSync(target, source.replace(anchor, replacement));
}

patch(
  "pkg/application/webview_window_options.go",
  "type WindowsWindow struct {",
  `type WindowsWindow struct {
	// NewWindowRequested 接管 WebView2 弹窗。回调在窗口的 COM 线程执行。
	NewWindowRequested func(source, target string)
`,
);
patch(
  "pkg/application/webview_window_windows.go",
  "\tw.startRequestCancellation(w.navigateInitialPage)",
  `	if opts.NewWindowRequested != nil {
		if err := chromium.HandleNewWindowRequests(opts.NewWindowRequested); err != nil {
			return w.setupChromiumConfigError(recovering, fmt.Errorf("register WebView2 NewWindowRequested: %w", err))
		}
	}

	w.startRequestCancellation(w.navigateInitialPage)`,
);
copyFileSync(
  "plugins/desktop/wails-patch/new_window_requested_windows.go.txt",
  join(
    dependency,
    "internal/webview2/pkg/edge/qisheng_new_window_requested_windows.go",
  ),
);

const workspace = join(output, "go.work");
const goVersion = /^go (\S+)/m.exec(readFileSync("go.mod", "utf8"))?.[1];
if (!goVersion) throw new Error("无法读取应用的 Go 版本");
writeFileSync(
  workspace,
  `go ${goVersion}\n\nuse ../..\n\nreplace ${modulePath} ${version} => ./wails-${version}\n`,
);
process.stdout.write(resolve(workspace).split("\\").join("/"));
