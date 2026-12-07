package desktop

import "github.com/wailsapp/wails/v3/pkg/application"

func pickDirectory(app *application.App, window application.Window) (string, error) {
	path, err := app.Dialog.OpenFile().
		AttachToWindow(window).
		SetTitle("选择项目文件夹").
		CanChooseFiles(false).
		CanChooseDirectories(true).
		PromptForSingleSelection()
	// Wails v3.1.0 将 Windows 的取消状态转换成内部错误，未公开该错误值。
	if err != nil && err.Error() == "cancelled by user" {
		return "", nil
	}
	return path, err
}
