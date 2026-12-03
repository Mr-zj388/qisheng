package secrets

import (
	"bytes"
	"fmt"
	"unsafe"

	"golang.org/x/sys/windows"
)

func protectSecret(value, entropy []byte) ([]byte, error) {
	input, extra := dataBlob(value), dataBlob(entropy)
	var output windows.DataBlob
	// 使用当前用户范围，且服务调用不得弹出界面。
	if err := windows.CryptProtectData(&input, nil, &extra, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output); err != nil {
		return nil, err
	}
	return copyAndFreeBlob(output)
}

func unprotectSecret(ciphertext, entropy []byte) ([]byte, error) {
	input, extra := dataBlob(ciphertext), dataBlob(entropy)
	var output windows.DataBlob
	if err := windows.CryptUnprotectData(&input, nil, &extra, 0, nil, windows.CRYPTPROTECT_UI_FORBIDDEN, &output); err != nil {
		return nil, err
	}
	return copyAndFreeBlob(output)
}

func dataBlob(data []byte) windows.DataBlob {
	return windows.DataBlob{Size: uint32(len(data)), Data: unsafe.SliceData(data)}
}

func copyAndFreeBlob(blob windows.DataBlob) ([]byte, error) {
	// 两个 DPAPI 调用均将输出交由调用者释放。解密输出含明文，释放前清零。
	buffer := unsafe.Slice(blob.Data, blob.Size)
	result := bytes.Clone(buffer)
	clear(buffer)
	if _, err := windows.LocalFree(windows.Handle(unsafe.Pointer(blob.Data))); err != nil {
		clear(result)
		return nil, fmt.Errorf("释放 DPAPI 输出缓冲区: %w", err)
	}
	return result, nil
}
