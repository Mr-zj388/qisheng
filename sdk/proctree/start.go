// Package proctree 启动和回收受控子进程树。
package proctree

import (
	"os/exec"
	"sync"
)

// Start 启动受控子进程树。调用方不要设置 cmd.SysProcAttr，Start 会接管它。
// Windows 用 CREATE_NO_WINDOW | CREATE_SUSPENDED 创建子进程，绑定独立 Job
// 后再恢复执行。绑定或恢复失败时回收挂起进程并返回错误，由调用方记录告警。
// 其他平台设置 Setpgid，停止时终止整个进程组。
//
// 启动成功后调用方负责调用 cmd.Wait 和 stop。即使直系子进程已经退出，
// 也要调用 stop 清理后代并释放句柄。stop 可以并发、重复调用。
// 不要用 exec.CommandContext 代替整树取消，它默认只终止直系子进程。
// 如需随 ctx 取消整棵树，请用 exec.Command 创建命令，Start 成功后调用
// context.AfterFunc(ctx, func() { _ = stop() })，仍由调用方负责 cmd.Wait()。
func Start(cmd *exec.Cmd) (stop func() error, err error) {
	stop, err = startProcessTree(cmd)
	if err != nil {
		return nil, err
	}
	return sync.OnceValue(stop), nil
}
