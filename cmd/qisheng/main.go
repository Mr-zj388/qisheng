package main

import (
	"fmt"
	"os"
	"time"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	"github.com/Mr-zj388/qisheng/plugins/agents"
	"github.com/Mr-zj388/qisheng/plugins/auth"
	"github.com/Mr-zj388/qisheng/plugins/conversations"
	"github.com/Mr-zj388/qisheng/plugins/desktop"
	"github.com/Mr-zj388/qisheng/plugins/egress"
	"github.com/Mr-zj388/qisheng/plugins/exa"
	"github.com/Mr-zj388/qisheng/plugins/llmapi"
	"github.com/Mr-zj388/qisheng/plugins/mcp"
	"github.com/Mr-zj388/qisheng/plugins/models"
	"github.com/Mr-zj388/qisheng/plugins/projects"
	"github.com/Mr-zj388/qisheng/plugins/secrets"
	"github.com/Mr-zj388/qisheng/plugins/server"
	"github.com/Mr-zj388/qisheng/plugins/shell"
	"github.com/Mr-zj388/qisheng/plugins/storage"
	"github.com/Mr-zj388/qisheng/plugins/system"
	"github.com/Mr-zj388/qisheng/plugins/tools"
	"github.com/Mr-zj388/qisheng/plugins/web"
	"github.com/Mr-zj388/qisheng/profiles"
	"github.com/Mr-zj388/qisheng/sdk"
	"github.com/spf13/cobra"
)

// version 由构建命令通过链接参数设置。
var version = "0.0.0-dev"
var guiBuild = "0"
var newServer = server.New
var newAuth = auth.New
var newSecrets = secrets.New
var loadProfile = profiles.Load

func main() {
	isPluginHost := selfHostGUIBuild && len(os.Args) > 1 && os.Args[1] == pluginHostCommand
	if guiBuild == "1" && !isPluginHost {
		if code := runDesktop(newServeCommand(loadProfile, builtinPlugins, true)); code != 0 {
			os.Exit(code)
		}
		return
	}
	os.Exit(runConsole(newRootCommand(loadProfile, builtinPlugins)))
}

func runConsole(root *cobra.Command) int {
	if err := root.Execute(); err != nil {
		_, _ = fmt.Fprintln(root.ErrOrStderr(), err)
		return 1
	}
	return 0
}

var builtinPlugins = func(dataDir string, instance *datadir.Instance) []sdk.Plugin {
	return []sdk.Plugin{
		newServer(version, dataDir, instance), storage.New(version),
		newSecrets(version), newAuth(version, time.Now), shell.New(version), system.New(version),
		egress.New(version), models.New(version), llmapi.New(version), tools.New(version),
		web.New(version), exa.New(version), mcp.New(version), agents.New(version), projects.New(version), conversations.New(version),
		desktop.New(version, dataDir),
	}
}
