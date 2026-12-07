package notes

import (
	_ "github.com/Mr-zj388/qisheng/plugins/server/listener" // want "插件不得导入其他插件的包，应通过生成的契约调用：github[.]com/Mr-zj388/qisheng/plugins/notes 导入了 github[.]com/Mr-zj388/qisheng/plugins/server/listener"
	_ "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
	_ "github.com/Mr-zj388/qisheng/sdk/gen/go/todos/v1"
)
