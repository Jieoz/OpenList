package handles

import (
	"context"
	"mime"
	"net/url"
	stdpath "path"
	"regexp"
	"strings"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/fs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/server/common"
	"github.com/gin-gonic/gin"
	"github.com/pkg/errors"
)

type FsGetDirectUploadInfoReq struct {
	model.PostUploadRequest
	Path        string `json:"path" form:"path"`
	FileName    string `json:"file_name" form:"file_name"`
	FileSize    int64  `json:"file_size" form:"file_size"`
	ContentType string `json:"content_type" form:"content_type"`
	Tool        string `json:"tool" form:"tool"`
}

// FsGetDirectUploadInfo returns the direct upload info if supported by the driver
// If the driver does not support direct upload, returns null for upload_info
func FsGetDirectUploadInfo(c *gin.Context) {
	var req FsGetDirectUploadInfoReq
	if err := c.ShouldBind(&req); err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	post := req.Tool == "115Post"
	if post {
		hash := regexp.MustCompile(`^[a-fA-F0-9]{40}$`)
		if req.FileSize < 1 || req.FileSize > model.PostUploadMaxSize || req.FileName == "" || req.FileName == "." || req.FileName == ".." || strings.ContainsAny(req.FileName, "/\\\x00") || !hash.MatchString(req.SHA1) || !hash.MatchString(req.PreSHA1) || (req.Stage != "prepare" && req.Stage != "init" && req.Stage != "challenge" && req.Stage != "status" && req.Stage != "resume" && req.Stage != "cancel") {
			common.ErrorStrResp(c, "invalid 115 direct upload metadata (maximum 4 GiB)", 400)
			return
		}
	}
	// Decode path
	path, err := url.PathUnescape(req.Path)
	if err != nil {
		common.ErrorResp(c, err, 400)
		return
	}
	// Get user and join path
	user, ok := c.Request.Context().Value(conf.UserKey).(*model.User)
	if !ok || user == nil || (post && (user.ID == 0 || user.IsGuest() || user.Disabled)) {
		common.ErrorStrResp(c, "authentication required", 403)
		return
	}
	path, err = user.JoinPath(path)
	if err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	if err := checkRelativePath(req.FileName); err != nil {
		common.ErrorResp(c, err, 403)
		return
	}
	// Resolve the destination once so permission checks and the issued upload
	// capability cannot target different paths.
	dstPath := stdpath.Join(path, req.FileName)
	path = stdpath.Dir(dstPath)
	req.FileName = stdpath.Base(dstPath)
	parentMeta, err := op.GetNearestMeta(path)
	if err != nil && !errors.Is(errors.Cause(err), errs.MetaNotFound) {
		common.ErrorResp(c, err, 500, true)
		return
	}
	if !user.CanWriteContent() && !common.CanWriteContentBypassUserPerms(parentMeta, path) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	if !common.CanWrite(user, parentMeta, path) {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	// A single-segment file name can still name a nested mount point.
	parentMountPath, err := op.GetStorageVirtualMountPath(path)
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	targetMountPath, err := op.GetStorageVirtualMountPath(dstPath)
	if err != nil {
		common.ErrorResp(c, err, 500)
		return
	}
	if parentMountPath != targetMountPath {
		common.ErrorResp(c, errs.PermissionDenied, 403)
		return
	}
	overwrite := c.GetHeader("Overwrite") != "false"
	if !overwrite && !post {
		res, err := fs.Get(c.Request.Context(), dstPath, &fs.GetArgs{NoLog: true})
		if err != nil && !errs.IsObjectNotFound(err) {
			common.ErrorResp(c, err, 500)
			return
		}
		if res != nil {
			common.ErrorStrResp(c, "file exists", 403)
			return
		}
	}
	if req.ContentType != "" {
		if _, _, err := mime.ParseMediaType(req.ContentType); err != nil {
			common.ErrorResp(c, err, 400)
			return
		}
	}
	ctx := context.WithValue(c, conf.DirectUploadContentTypeKey, req.ContentType)
	if post {
		ctx = context.WithValue(c.Request.Context(), conf.DirectUploadContentTypeKey, req.ContentType)
		req.PostUploadRequest.Path = path
		ctx = context.WithValue(ctx, model.PostUploadContextKey, req.PostUploadRequest)
	}
	directUploadInfo, err := fs.GetDirectUploadInfo(ctx, req.Tool, path, req.FileName, req.FileSize, overwrite)
	if err != nil {
		if post {
			// Surface the driver's real reason (stage + upstream code) instead
			// of a static refusal the browser cannot act on.
			common.ErrorStrResp(c, err.Error(), 400)
			return
		}
		if !overwrite && errs.IsObjectAlreadyExists(err) {
			common.ErrorStrResp(c, "file exists", 403)
			return
		}
		common.ErrorResp(c, err, 500)
		return
	}
	common.SuccessResp(c, directUploadInfo)
}
