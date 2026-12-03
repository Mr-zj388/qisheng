//go:build !windows

package secrets

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var errDPAPIUnavailable = errs.New("SECRET_DPAPI_UNAVAILABLE", http.StatusNotImplemented, codes.Unimplemented, "密钥加解密需要 Windows DPAPI")

func protectSecret(_, _ []byte) ([]byte, error) {
	return nil, errDPAPIUnavailable
}

func unprotectSecret(_, _ []byte) ([]byte, error) {
	return nil, errDPAPIUnavailable
}
