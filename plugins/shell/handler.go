package shell

import (
	"context"

	shellv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/shell/v1"
)

type shellService struct {
	shellv1.UnimplementedShellServiceServer
}

func (shellService) GetEntryPath(context.Context, *shellv1.GetEntryPathRequest) (*shellv1.GetEntryPathResponse, error) {
	return &shellv1.GetEntryPathResponse{Path: entryPath}, nil
}
