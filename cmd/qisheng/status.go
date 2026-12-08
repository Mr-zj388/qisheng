package main

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"time"

	"github.com/Mr-zj388/qisheng/internal/datadir"
	kernelv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/kernel/v1"
	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	"github.com/spf13/cobra"
	"google.golang.org/protobuf/encoding/protojson"
)

var statusLabels = map[kernelv1.PluginState]string{
	kernelv1.PluginState_PLUGIN_STATE_WAITING_DEPENDENCIES: "等待依赖",
	kernelv1.PluginState_PLUGIN_STATE_LOADING:              "加载中",
	kernelv1.PluginState_PLUGIN_STATE_RUNNING:              "运行中",
	kernelv1.PluginState_PLUGIN_STATE_UNLOADING:            "卸载中",
	kernelv1.PluginState_PLUGIN_STATE_UNLOADED:             "已卸载",
	kernelv1.PluginState_PLUGIN_STATE_FAILED:               "失败",
	kernelv1.PluginState_PLUGIN_STATE_DISABLED:             "已停用",
}

var executionModeLabels = map[kernelv1.ExecutionMode]string{
	kernelv1.ExecutionMode_EXECUTION_MODE_IN_PROCESS:     "进程内",
	kernelv1.ExecutionMode_EXECUTION_MODE_OUT_OF_PROCESS: "进程外",
}

func newStatusCommand() *cobra.Command {
	var dataDir string
	cmd := &cobra.Command{
		Use:   "status",
		Short: "查看正在运行的奇胜实例和插件状态",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			dir, err := datadir.Resolve(dataDir)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 5*time.Second)
			defer cancel()
			status, err := requestInstanceStatus(ctx, dir)
			if err != nil {
				return err
			}
			var output strings.Builder
			fmt.Fprintf(&output, "组合：%s\n版本：%s\nHTTP 端口：%d\n插件：\n", status.GetProfile(), status.GetVersion(), status.GetHttpPort())
			for _, plugin := range status.GetPlugins() {
				label, ok := statusLabels[plugin.GetState()]
				if !ok {
					label = "未知"
				}
				executionMode := executionModeLabels[plugin.GetExecutionMode()]
				if executionMode == "" {
					executionMode = "未知"
				}
				fmt.Fprintf(&output, "  %s\t%s\t%s", plugin.GetId(), label, executionMode)
				if pid := plugin.GetPid(); pid > 0 {
					fmt.Fprintf(&output, "\tPID %d", pid)
				}
				output.WriteByte('\n')
			}
			_, err = fmt.Fprint(cmd.OutOrStdout(), output.String())
			return err
		},
	}
	cmd.Flags().StringVar(&dataDir, "data-dir", "", "数据目录（其次用 QISHENG_DATA_DIR，默认 %LOCALAPPDATA%\\Qisheng）")
	return cmd
}

func requestInstanceStatus(ctx context.Context, dataDir string) (*serverv1.InstanceStatus, error) {
	client := newLocalHTTPClient(dataDir)
	defer client.CloseIdleConnections()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, "http://qisheng/api/server/status?details=runtime", nil)
	if err != nil {
		return nil, err
	}
	response, err := client.Do(req)
	if err != nil {
		return nil, localConnectionError(err)
	}
	defer func() { _ = response.Body.Close() }()
	if response.StatusCode != http.StatusOK {
		return nil, fmt.Errorf("读取实例状态失败（HTTP %d）", response.StatusCode)
	}
	var body struct {
		Code int             `json:"code"`
		Data json.RawMessage `json:"data"`
	}
	var result serverv1.InstanceStatus
	if err := json.NewDecoder(response.Body).Decode(&body); err != nil {
		return nil, fmt.Errorf("读取实例状态响应: %w", err)
	}
	if err := protojson.Unmarshal(body.Data, &result); err != nil {
		return nil, fmt.Errorf("解析实例状态: %w", err)
	}
	if body.Code != http.StatusOK || result.GetProfile() == "" || result.GetVersion() == "" ||
		result.GetHttpPort() < 1 || result.GetHttpPort() > 65535 {
		return nil, fmt.Errorf("运行中的奇胜返回了无效的实例状态")
	}
	return &result, nil
}
