package sdk_test

import (
	_ "github.com/Mr-zj388/qisheng/plugins/server/listener" // want "内核、SDK 和工具层不得导入插件包：github[.]com/Mr-zj388/qisheng/sdk_test 导入了 github[.]com/Mr-zj388/qisheng/plugins/server/listener"
	_ "github.com/Mr-zj388/qisheng/sdk"
)
