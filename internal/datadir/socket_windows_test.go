package datadir

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"golang.org/x/sys/windows"
)

func TestListenReportsOccupiedSocketPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "qisheng.sock")
	if err := os.WriteFile(path, nil, 0o600); err != nil {
		t.Fatal(err)
	}
	instance := Instance{path: path}
	if _, err := instance.Listen(); err == nil || !strings.Contains(err.Error(), "本机套接字路径 "+path) {
		t.Fatalf("套接字被占用时应显示原始路径 %s：%v", path, err)
	}
}

func TestSocketPeerIdentity(t *testing.T) {
	user, err := windows.CreateWellKnownSid(windows.WinBuiltinUsersSid)
	if err != nil {
		t.Fatal(err)
	}
	otherUser, err := windows.CreateWellKnownSid(windows.WinBuiltinAdministratorsSid)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name    string
		local   bool
		peer    bool
		allowed bool
	}{
		{"双方普通权限", false, false, true},
		{"双方提权", true, true, true},
		{"本端普通权限对端提权", false, true, false},
		{"本端提权对端普通权限", true, false, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			local := processIdentity{sid: user, elevated: tc.local}
			peer := processIdentity{sid: user, elevated: tc.peer}
			if got := local.matches(peer); got != tc.allowed {
				t.Errorf("同一用户的连接许可为 %t，期望 %t", got, tc.allowed)
			}
			peer.sid = otherUser
			if local.matches(peer) {
				t.Error("不应允许不同用户连接")
			}
			info := InstanceInfo{Elevated: tc.peer}
			if hint := info.elevationHint(tc.local); (hint == "") != tc.allowed {
				t.Errorf("客户端权限提示与套接字校验不一致：%q", hint)
			}
		})
	}
}
