package llmapi

import (
	_ "github.com/Mr-zj388/qisheng/internal/datadir"   // want "业务层插件仅可在测试文件中导入登记的根目录 internal 测试替身"
	_ "github.com/Mr-zj388/qisheng/internal/fakemodel" // want "业务层插件仅可在测试文件中导入登记的根目录 internal 测试替身"
	_ "github.com/Mr-zj388/qisheng/internal/modeltest" // want "业务层插件仅可在测试文件中导入登记的根目录 internal 测试替身"
)
