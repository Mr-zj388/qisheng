package windialog

import (
	"fmt"
	"syscall"
	"unsafe"

	"golang.org/x/sys/windows"
)

const (
	clsctxInprocServer = 1
	fosNoChangeDir     = 0x8
	fosPickFolders     = 0x20
	fosForceFileSystem = 0x40
	fosPathMustExist   = 0x800
	sigdnFileSysPath   = 0x80058000
	hresultCanceled    = 0x80070000 | uint32(windows.ERROR_CANCELLED)
)

var (
	coCreateInstance = windows.NewLazySystemDLL("ole32.dll").NewProc("CoCreateInstance")
	// CLSID_FileOpenDialog 和 IID_IFileOpenDialog。
	fileOpenDialogClass     = windows.GUID{Data1: 0xDC1C5A9C, Data2: 0xE88A, Data3: 0x4DDE, Data4: [8]byte{0xA5, 0xA1, 0x60, 0xF8, 0x2A, 0x20, 0xAE, 0xF7}}
	fileOpenDialogInterface = windows.GUID{Data1: 0xD57C7288, Data2: 0xD4AD, Data3: 0x4768, Data4: [8]byte{0xBE, 0x02, 0x9D, 0x96, 0x95, 0x32, 0xD9, 0x60}}
)

// vtable 按 Windows SDK 的声明顺序，保留未调用的方法槽位。
type fileOpenDialog struct {
	vtable *struct {
		_          [2]uintptr // IUnknown 的 QueryInterface、AddRef。
		release    uintptr
		show       uintptr // IModalWindow。
		_          [5]uintptr
		setOptions uintptr
		_          [7]uintptr
		setTitle   uintptr
		_          [2]uintptr
		getResult  uintptr
	}
}

type shellItem struct {
	vtable *struct {
		_              [2]uintptr
		release        uintptr
		_              [2]uintptr
		getDisplayName uintptr
	}
}

// PickDirectory 在调用者已初始化的窗口 STA 线程上打开系统文件夹选择框。
func PickDirectory(owner windows.HWND) (string, error) {
	var dialog *fileOpenDialog
	hr, _, _ := coCreateInstance.Call(
		uintptr(unsafe.Pointer(&fileOpenDialogClass)), 0, clsctxInprocServer,
		uintptr(unsafe.Pointer(&fileOpenDialogInterface)), uintptr(unsafe.Pointer(&dialog)),
	)
	if err := hresultError(hr); err != nil {
		return "", fmt.Errorf("创建 IFileOpenDialog: %w", err)
	}
	defer func() { _, _, _ = syscall.SyscallN(dialog.vtable.release, uintptr(unsafe.Pointer(dialog))) }()

	hr, _, _ = syscall.SyscallN(dialog.vtable.setOptions, uintptr(unsafe.Pointer(dialog)),
		fosPickFolders|fosForceFileSystem|fosPathMustExist|fosNoChangeDir)
	if err := hresultError(hr); err != nil {
		return "", fmt.Errorf("设置文件夹选择选项: %w", err)
	}
	title := windows.StringToUTF16Ptr("选择项目文件夹")
	hr, _, _ = syscall.SyscallN(dialog.vtable.setTitle, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(title)))
	if err := hresultError(hr); err != nil {
		return "", fmt.Errorf("设置文件夹选择框标题: %w", err)
	}
	hr, _, _ = syscall.SyscallN(dialog.vtable.show, uintptr(unsafe.Pointer(dialog)), uintptr(owner))
	if uint32(hr) == hresultCanceled {
		return "", nil
	}
	if err := hresultError(hr); err != nil {
		return "", fmt.Errorf("显示文件夹选择框: %w", err)
	}

	var item *shellItem
	hr, _, _ = syscall.SyscallN(dialog.vtable.getResult, uintptr(unsafe.Pointer(dialog)), uintptr(unsafe.Pointer(&item)))
	if err := hresultError(hr); err != nil {
		return "", fmt.Errorf("获取所选文件夹: %w", err)
	}
	defer func() { _, _, _ = syscall.SyscallN(item.vtable.release, uintptr(unsafe.Pointer(item))) }()

	var path *uint16
	hr, _, _ = syscall.SyscallN(item.vtable.getDisplayName, uintptr(unsafe.Pointer(item)), sigdnFileSysPath, uintptr(unsafe.Pointer(&path)))
	if err := hresultError(hr); err != nil {
		return "", fmt.Errorf("获取所选文件夹的路径: %w", err)
	}
	defer windows.CoTaskMemFree(unsafe.Pointer(path))
	return windows.UTF16PtrToString(path), nil
}

func hresultError(hr uintptr) error {
	if int32(hr) < 0 {
		return fmt.Errorf("HRESULT 0x%08X", uint32(hr))
	}
	return nil
}
