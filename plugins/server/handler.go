package server

import (
	"context"

	serverv1 "github.com/Mr-zj388/qisheng/sdk/gen/go/server/v1"
)

type httpService struct {
	serverv1.UnimplementedHTTPServiceServer
	origin string
}

func (s httpService) GetOrigin(context.Context, *serverv1.GetOriginRequest) (*serverv1.GetOriginResponse, error) {
	return &serverv1.GetOriginResponse{Origin: s.origin}, nil
}
