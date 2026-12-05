// Whole-file POST adaptation of Open115.Put (AGPL-3.0).
// No file body, arbitrary signing target or deletion is accepted here.
package _115_open

import (
	"context"
	"crypto/hmac"
	"crypto/rand"
	"crypto/sha1"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	sdk "github.com/OpenListTeam/115-sdk-go"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/pkg/utils"
)

var errPostRequest = errors.New("invalid or expired 115 direct upload request")
var errPostUpstream = errors.New("115 direct upload could not be verified; check session status before retrying")
var postSHA1 = regexp.MustCompile(`^[A-Fa-f0-9]{40}$`)
var postEndpoint = regexp.MustCompile(`^oss-[a-z0-9-]+\.aliyuncs\.com$`)
var postBucket = regexp.MustCompile(`^[a-z0-9][a-z0-9-]{1,61}[a-z0-9]$`)

// postErr names the failing stage and preserves the upstream 115 code and
// message so the browser shows the real reason instead of a generic refusal.
func postErr(stage string, err error) error {
	var sdkErr *sdk.Error
	if errors.As(err, &sdkErr) {
		return fmt.Errorf("115 %s: %s (code %d)", stage, sdkErr.Message, sdkErr.Code)
	}
	return fmt.Errorf("115 %s: %v", stage, err)
}

func postDefinite(err error) bool {
	var sdkErr *sdk.Error
	return errors.As(err, &sdkErr)
}

type postSession struct {
	user                                 uint
	storageID                            uint
	mount, root                          string
	basePath, path, dir, name, sha1, pre string
	size                                 int64
	expires                              time.Time
	stage                                string
	signKey                              string
	challenge                            []int64
	pickCode                             string
	resumes                              int
}

func (d *Open115) GetDirectUploadTools() []string { return []string{"115Post"} }

func (d *Open115) GetDirectUploadInfo(ctx context.Context, tool string, dir model.Obj, name string, size int64) (any, error) {
	req, ok := ctx.Value(model.PostUploadContextKey).(model.PostUploadRequest)
	user, _ := ctx.Value(conf.UserKey).(*model.User)
	if !ok || tool != "115Post" || user == nil || user.ID == 0 || user.IsGuest() || user.Disabled || dir == nil || !dir.IsDir() || dir.GetID() == "" || name == "" || name == "." || name == ".." || strings.ContainsAny(name, "/\\\x00") || size < 1 || size > model.PostUploadMaxSize || !postSHA1.MatchString(req.SHA1) || !postSHA1.MatchString(req.PreSHA1) || req.Path == "" {
		return nil, errPostRequest
	}
	d.postMu.Lock()
	defer d.postMu.Unlock()
	if d.postSessions == nil {
		d.postSessions = make(map[string]*postSession)
	}
	now := time.Now()
	for id, s := range d.postSessions {
		if !now.Before(s.expires) {
			delete(d.postSessions, id)
		}
	}
	var s *postSession
	if req.Stage == "prepare" {
		if req.Session == "" {
			// Retry a lost pure handshake by exact bound destination, never init.
			for id, existing := range d.postSessions {
				if existing.dir == dir.GetID() && existing.name == name {
					req.Session = id
					break
				}
			}
		}
		if req.Session == "" {
			userCount := 0
			for _, existing := range d.postSessions {
				if existing.user == user.ID {
					userCount++
				}
			}
			if userCount >= 8 || len(d.postSessions) >= 64 {
				return nil, errors.New("115 direct upload session limit reached")
			}
			for _, existing := range d.postSessions {
				if existing.dir == dir.GetID() && existing.name == name {
					return nil, errors.New("file name reserved by a direct upload session")
				}
			}
			files, err := d.List(ctx, dir, model.ListArgs{})
			if err != nil {
				return nil, postErr("list", err)
			}
			for _, f := range files {
				if f.GetName() == name {
					return nil, errors.New("file exists; 115 direct upload never overwrites")
				}
			}
			id := make([]byte, 24)
			if _, err := rand.Read(id); err != nil {
				return nil, errPostRequest
			}
			req.Session = hex.EncodeToString(id)
			s = &postSession{user: user.ID, storageID: d.Storage.ID, mount: d.MountPath, root: d.GetRootId(), basePath: user.BasePath, path: req.Path, dir: dir.GetID(), name: name, size: size, sha1: strings.ToUpper(req.SHA1), pre: strings.ToUpper(req.PreSHA1), expires: now.Add(15 * time.Minute), stage: "prepared"}
			d.postSessions[req.Session] = s
		}
	}
	s = d.postSessions[req.Session]
	if s == nil || s.storageID != d.Storage.ID || s.mount != d.MountPath || s.root != d.GetRootId() || s.user != user.ID || s.basePath != user.BasePath || s.path != req.Path || s.dir != dir.GetID() || s.name != name || s.size != size || s.sha1 != strings.ToUpper(req.SHA1) || s.pre != strings.ToUpper(req.PreSHA1) {
		return nil, errPostRequest
	}
	switch req.Stage {
	case "prepare":
		if s.stage == "prepared" {
			return &model.PostUploadInfo{Stage: "prepared", Session: req.Session, Expires: s.expires.Unix()}, nil
		}
		return d.postStatus(ctx, dir, s, req.Session)
	case "init":
		if s.stage != "prepared" {
			return d.postStatus(ctx, dir, s, req.Session)
		}
		// Consume once before any possible write, including uncertain failures.
		s.stage = "confirming"
		files, err := d.List(ctx, dir, model.ListArgs{})
		if err != nil {
			return nil, postErr("list", err)
		}
		for _, f := range files {
			if f.GetName() == name {
				return nil, errors.New("file exists; 115 direct upload never overwrites")
			}
		}
		if err := d.WaitLimit(ctx); err != nil {
			return nil, postErr("rate limit", err)
		}
		resp, err := d.client.UploadInit(ctx, &sdk.UploadInitReq{FileName: name, FileSize: size, Target: s.dir, FileID: s.sha1, PreID: s.pre})
		if err != nil {
			if postDefinite(err) {
				// 115 answered with a definite business error: nothing was
				// created upstream, so surface the real reason instead of
				// reconciling an upload that cannot exist.
				return nil, postErr("upload init", err)
			}
			// Ambiguous transport failure: reconcile through the status path.
			return d.postStatus(ctx, dir, s, req.Session)
		}
		return d.postInitResult(ctx, dir, s, req.Session, resp, true)
	case "status":
		return d.postStatus(ctx, dir, s, req.Session)
	case "cancel":
		info, err := d.postStatus(ctx, dir, s, req.Session)
		if err != nil {
			return nil, err
		}
		s.stage = "cancelled"
		s.signKey = ""
		if info.Stage != "confirmed" {
			info.Stage = "unconfirmed"
		}
		return info, nil
	case "challenge":
		if s.stage != "challenge" || !postSHA1.MatchString(req.RangeSHA1) {
			return nil, errPostRequest
		}
		// Consume before the write: an ambiguous API failure must never replay it.
		s.stage = "confirming"
		key := s.signKey
		s.signKey = ""
		// A competing external upload may have appeared while the browser hashed.
		info, err := d.postStatus(ctx, dir, s, req.Session)
		if err != nil {
			return nil, err
		}
		if info.Stage == "confirmed" {
			return info, nil
		}
		if err := d.WaitLimit(ctx); err != nil {
			return nil, postErr("rate limit", err)
		}
		resp, err := d.client.UploadInit(ctx, &sdk.UploadInitReq{FileName: s.name, FileSize: s.size, Target: s.dir, FileID: s.sha1, PreID: s.pre, SignKey: key, SignVal: strings.ToUpper(req.RangeSHA1)})
		if err != nil {
			if postDefinite(err) {
				return nil, postErr("upload challenge", err)
			}
			return d.postStatus(ctx, dir, s, req.Session)
		}
		return d.postInitResult(ctx, dir, s, req.Session, resp, false)
	case "resume":
		if (s.stage != "upload" && s.stage != "confirming") || s.pickCode == "" {
			return nil, errPostRequest
		}
		if s.resumes >= 2 {
			return nil, errors.New("115 direct upload resume budget exhausted; retry the upload later")
		}
		// Consume before the external write, mirroring init: an uncertain
		// failure must never replay resume against a new policy.
		s.stage = "confirming"
		if err := d.WaitLimit(ctx); err != nil {
			return nil, postErr("rate limit", err)
		}
		resumeResp, err := d.client.UploadResume(ctx, &sdk.UploadResumeReq{FileSize: s.size, Target: s.dir, FileID: s.sha1, PickCode: s.pickCode})
		if err != nil {
			return nil, postErr("upload resume", err)
		}
		if resumeResp.Bucket == "" || resumeResp.Object == "" {
			return nil, errors.New("115 upload resume: incomplete response")
		}
		if err := d.WaitLimit(ctx); err != nil {
			return nil, postErr("rate limit", err)
		}
		token, err := d.client.UploadGetToken(ctx)
		if err != nil {
			return nil, postErr("upload get_token", err)
		}
		// Keep the reissued signature strictly inside the session reservation.
		tokenCopy := *token
		tokenExpiry, err := time.Parse(time.RFC3339, token.Expiration)
		if err != nil {
			return nil, postErr("upload get_token", err)
		}
		if tokenExpiry.After(s.expires) {
			tokenCopy.Expiration = s.expires.UTC().Format(time.RFC3339)
		}
		info, err := postPolicy(&tokenCopy, &sdk.UploadInitResp{Bucket: resumeResp.Bucket, Object: resumeResp.Object, Callback: resumeResp.Callback}, s.size, time.Now())
		if err != nil {
			return nil, err
		}
		s.stage = "upload"
		s.resumes++
		info.Session = req.Session
		info.Expires = s.expires.Unix()
		return info, nil
	default:
		return nil, errPostRequest
	}
}

func (d *Open115) postInitResult(ctx context.Context, dir model.Obj, s *postSession, id string, resp *sdk.UploadInitResp, allowChallenge bool) (*model.PostUploadInfo, error) {
	if resp == nil {
		return nil, errors.New("115 upload init: empty response")
	}
	if resp.PickCode != "" {
		s.pickCode = resp.PickCode
	}
	if resp.Status == 2 {
		return d.postStatus(ctx, dir, s, id)
	}
	if resp.Status == 6 || resp.Status == 7 || resp.Status == 8 {
		if !allowChallenge || resp.SignKey == "" {
			return nil, fmt.Errorf("115 upload init: challenge required but unavailable (status %d)", resp.Status)
		}
		parts := strings.Split(resp.SignCheck, "-")
		if len(parts) != 2 {
			return nil, errors.New("115 upload init: invalid challenge range")
		}
		for _, p := range parts {
			if p == "" || strings.Trim(p, "0123456789") != "" {
				return nil, errors.New("115 upload init: invalid challenge range")
			}
		}
		start, e1 := strconv.ParseInt(parts[0], 10, 64)
		end, e2 := strconv.ParseInt(parts[1], 10, 64)
		if e1 != nil || e2 != nil || start < 0 || end < start || end >= s.size {
			return nil, errors.New("115 upload init: invalid challenge range")
		}
		s.signKey = resp.SignKey
		s.challenge = []int64{start, end}
		s.stage = "challenge"
		return &model.PostUploadInfo{Stage: "challenge", Session: id, Expires: s.expires.Unix(), Range: s.challenge}, nil
	}
	if resp.Status != 1 {
		return nil, fmt.Errorf("115 upload init rejected the request (status %d)", resp.Status)
	}
	if err := d.WaitLimit(ctx); err != nil {
		return nil, postErr("rate limit", err)
	}
	token, err := d.client.UploadGetToken(ctx)
	if err != nil {
		return nil, postErr("upload get_token", err)
	}
	// Keep the signature strictly inside the name reservation, including a
	// challenge submitted close to session expiry.
	tokenCopy := *token
	tokenExpiry, err := time.Parse(time.RFC3339, token.Expiration)
	if err != nil {
		return nil, postErr("upload get_token", err)
	}
	if tokenExpiry.After(s.expires) {
		tokenCopy.Expiration = s.expires.UTC().Format(time.RFC3339)
	}
	info, err := postPolicy(&tokenCopy, resp, s.size, time.Now())
	if err != nil {
		return nil, err
	}
	s.stage = "upload"
	info.Session = id
	info.Expires = s.expires.Unix()
	return info, nil
}

func (d *Open115) postStatus(ctx context.Context, dir model.Obj, s *postSession, id string) (*model.PostUploadInfo, error) {
	// Call the driver directly: never trust the directory cache or opaque response.
	files, err := d.List(ctx, dir, model.ListArgs{})
	if err != nil {
		return nil, postErr("list", err)
	}
	info := &model.PostUploadInfo{Stage: "confirming", Session: id, Expires: s.expires.Unix()}
	count := 0
	for _, f := range files {
		if f.GetName() != s.name {
			continue
		}
		count++
		object, ok := f.(*Obj)
		if !ok || object.Pid != s.dir {
			return nil, errors.New("115 registration directory mismatch")
		}
		if count > 1 || f.IsDir() || f.GetID() == "" || f.GetSize() != s.size || !strings.EqualFold(f.GetHash().GetHash(utils.SHA1), s.sha1) {
			return nil, errors.New("115 registration identity mismatch")
		}
		info.Stage = "confirmed"
		info.FileID = f.GetID()
	}
	return info, nil
}

func postPolicy(token *sdk.UploadGetTokenResp, init *sdk.UploadInitResp, size int64, now time.Time) (*model.PostUploadInfo, error) {
	endpoint, err := url.Parse(token.Endpoint)
	if err != nil || endpoint.Scheme != "https" || endpoint.User != nil || endpoint.Port() != "" || endpoint.RawQuery != "" || endpoint.Fragment != "" || (endpoint.Path != "" && endpoint.Path != "/") || !postEndpoint.MatchString(endpoint.Hostname()) || !postBucket.MatchString(init.Bucket) || init.Object == "" || token.AccessKeyId == "" || token.AccessKeySecret == "" || token.SecurityToken == "" {
		return nil, errors.New("115 upload policy: credentials or endpoint rejected")
	}
	expires, err := time.Parse(time.RFC3339, token.Expiration)
	if err != nil {
		return nil, errors.New("115 upload policy: token expiry rejected")
	}
	expires = expires.Add(-30 * time.Second)
	if max := now.Add(5 * time.Minute); expires.After(max) {
		expires = max
	}
	if !expires.After(now.Add(30 * time.Second)) {
		return nil, errors.New("115 upload policy: signing window too short")
	}
	var callback map[string]any
	if json.Unmarshal([]byte(init.Callback.Value.Callback), &callback) != nil || callback["callbackUrl"] == nil {
		return nil, errors.New("115 upload policy: callback rejected")
	}
	fields := map[string]string{"key": init.Object, "OSSAccessKeyId": token.AccessKeyId, "x-oss-security-token": token.SecurityToken, "callback": base64.StdEncoding.EncodeToString([]byte(init.Callback.Value.Callback)), "success_action_status": "200"}
	var vars map[string]string
	if json.Unmarshal([]byte(init.Callback.Value.CallbackVar), &vars) != nil || len(vars) == 0 {
		return nil, errors.New("115 upload policy: callback vars rejected")
	}
	for k, v := range vars {
		if !strings.HasPrefix(k, "x:") || len(k) < 3 {
			return nil, errors.New("115 upload policy: callback vars rejected")
		}
		fields[k] = v
	}
	conditions := []any{[]any{"content-length-range", size, size}, map[string]string{"bucket": init.Bucket}}
	for k, v := range fields {
		conditions = append(conditions, map[string]string{k: v})
	}
	policy, err := json.Marshal(map[string]any{"expiration": expires.UTC().Format(time.RFC3339), "conditions": conditions})
	if err != nil {
		return nil, errors.New("115 upload policy: marshal failed")
	}
	encoded := base64.StdEncoding.EncodeToString(policy)
	mac := hmac.New(sha1.New, []byte(token.AccessKeySecret))
	mac.Write([]byte(encoded))
	fields["policy"] = encoded
	fields["Signature"] = base64.StdEncoding.EncodeToString(mac.Sum(nil))
	return &model.PostUploadInfo{Stage: "upload", UploadURL: "https://" + init.Bucket + "." + endpoint.Hostname() + "/", Fields: fields, Deadline: expires.Unix()}, nil
}
