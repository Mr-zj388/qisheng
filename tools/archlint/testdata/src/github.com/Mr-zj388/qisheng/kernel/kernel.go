package kernel

import (
	_ "github.com/Mr-zj388/qisheng/gen/go/kernel/v1"
	_ "github.com/Mr-zj388/qisheng/plugins/server" // want "内核、SDK 和工具层不得导入插件包：github[.]com/Mr-zj388/qisheng/kernel 导入了 github[.]com/Mr-zj388/qisheng/plugins/server"
)
