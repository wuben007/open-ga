//go:build !windows

package crypto

import "errors"

// 非 Windows 平台不落盘包装密钥：容器/服务器上把主密钥写进数据目录等于没加密。
// 需要重启后自动解锁时，请通过环境变量 RG_MASTER_PASSPHRASE 提供主密码。

func wrapKey(plain []byte) ([]byte, error) {
	return nil, errors.New("当前平台不支持自动解锁包装")
}

func unwrapKey(wrapped []byte) ([]byte, error) {
	return nil, errors.New("当前平台不支持自动解锁包装")
}
