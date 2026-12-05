//go:build windows

package crypto

import (
	"errors"
	"fmt"
	"syscall"
	"unsafe"
)

// 用 Windows DPAPI 包装主密钥：密文只能被「同一台机器的同一个 Windows 账户」解开。
// 这样服务重启后可以自动解锁，而把数据目录整体拷到别的机器上依然解不开。

var (
	modcrypt32  = syscall.NewLazyDLL("crypt32.dll")
	modkernel32 = syscall.NewLazyDLL("kernel32.dll")

	procCryptProtectData   = modcrypt32.NewProc("CryptProtectData")
	procCryptUnprotectData = modcrypt32.NewProc("CryptUnprotectData")
	procLocalFree          = modkernel32.NewProc("LocalFree")
)

const cryptProtectUIForbidden = 0x1

type dataBlob struct {
	cbData uint32
	pbData *byte
}

func newBlob(b []byte) dataBlob {
	if len(b) == 0 {
		return dataBlob{}
	}
	return dataBlob{cbData: uint32(len(b)), pbData: &b[0]}
}

func (b dataBlob) bytes() []byte {
	if b.pbData == nil || b.cbData == 0 {
		return nil
	}
	out := make([]byte, b.cbData)
	copy(out, unsafe.Slice(b.pbData, b.cbData))
	return out
}

// wrapKey 用当前用户凭据加密主密钥。
func wrapKey(plain []byte) ([]byte, error) {
	if len(plain) == 0 {
		return nil, errors.New("空密钥")
	}
	in := newBlob(plain)
	var out dataBlob
	r, _, err := procCryptProtectData.Call(
		uintptr(unsafe.Pointer(&in)),
		0, 0, 0, 0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&out)),
	)
	if r == 0 {
		return nil, fmt.Errorf("DPAPI 加密失败: %w", err)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	return out.bytes(), nil
}

// unwrapKey 解开包装的主密钥。换了用户或换了机器会失败。
func unwrapKey(wrapped []byte) ([]byte, error) {
	if len(wrapped) == 0 {
		return nil, errors.New("空密文")
	}
	in := newBlob(wrapped)
	var out dataBlob
	r, _, err := procCryptUnprotectData.Call(
		uintptr(unsafe.Pointer(&in)),
		0, 0, 0, 0,
		cryptProtectUIForbidden,
		uintptr(unsafe.Pointer(&out)),
	)
	if r == 0 {
		return nil, fmt.Errorf("DPAPI 解密失败: %w", err)
	}
	defer procLocalFree.Call(uintptr(unsafe.Pointer(out.pbData)))
	return out.bytes(), nil
}
