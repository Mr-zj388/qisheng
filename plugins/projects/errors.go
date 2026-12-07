package projects

import (
	"net/http"

	"github.com/Mr-zj388/qisheng/sdk/errs"
	"google.golang.org/grpc/codes"
)

var (
	errAbsoluteDirectory = errs.New("PROJECT_DIRECTORY_NOT_ABSOLUTE", http.StatusUnprocessableEntity, codes.InvalidArgument, "项目目录必须是绝对路径")
	errLocalDirectory    = errs.New("PROJECT_DIRECTORY_NOT_LOCAL", http.StatusUnprocessableEntity, codes.InvalidArgument, "项目目录必须位于本地卷，请勿使用网络共享或映射网络盘")
	errMissingDirectory  = errs.New("PROJECT_DIRECTORY_NOT_FOUND", http.StatusUnprocessableEntity, codes.InvalidArgument, "项目目录不存在")
	errNotDirectory      = errs.New("PROJECT_PATH_NOT_DIRECTORY", http.StatusUnprocessableEntity, codes.InvalidArgument, "该路径不是文件夹")
	errUnreadablePath    = errs.New("PROJECT_DIRECTORY_UNREADABLE", http.StatusUnprocessableEntity, codes.InvalidArgument, "无法访问项目目录，请检查路径和权限")
	errInvalidProjectID  = errs.New("INVALID_PROJECT_ID", http.StatusUnprocessableEntity, codes.InvalidArgument, "项目 ID 无效")
	errInvalidName       = errs.New("INVALID_PROJECT_NAME", http.StatusUnprocessableEntity, codes.InvalidArgument, "项目名称必须是非空的单行文本")
	errProjectNotFound   = errs.New("PROJECT_NOT_FOUND", http.StatusNotFound, codes.NotFound, "找不到项目")
)
