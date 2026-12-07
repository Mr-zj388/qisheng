package text

import (
	_ "strings"

	_ "github.com/Mr-zj388/qisheng-extra/plugins/server"
	_ "github.com/Mr-zj388/qisheng/pkg/format"           // want "工具层仅可依赖标准库和第三方库：github[.]com/Mr-zj388/qisheng/pkg/text 导入了 github[.]com/Mr-zj388/qisheng/pkg/format"
	_ "github.com/Mr-zj388/qisheng/plugins/server"       // want "内核、SDK 和工具层不得导入插件包：github[.]com/Mr-zj388/qisheng/pkg/text 导入了 github[.]com/Mr-zj388/qisheng/plugins/server"
	_ "github.com/Mr-zj388/qisheng/sdk/gen/go/common/v1" // want "工具层仅可依赖标准库和第三方库：github[.]com/Mr-zj388/qisheng/pkg/text 导入了 github[.]com/Mr-zj388/qisheng/sdk/gen/go/common/v1"
)
