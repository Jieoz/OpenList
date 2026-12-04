package _115_open

import (
	"context"
	"encoding/json"
	sdk "github.com/OpenListTeam/115-sdk-go"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"
)

// Fake SDK transport: no network and no real 115 credentials.
type postFixtureTransport func(*http.Request) (*http.Response, error)

func (f postFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func postFixture(t *testing.T, mutate ...func(*http.Request, map[string]any)) (*Open115, *bool, *int) {
	t.Helper()
	registered := false
	inits := 0
	d := &Open115{Storage: model.Storage{ID: 42, MountPath: "/fixture"}, Addition: Addition{PageSize: 200}}
	d.client = sdk.New().SetHttpClient(&http.Client{Transport: postFixtureTransport(func(r *http.Request) (*http.Response, error) {
		var data any
		switch {
		case strings.Contains(r.URL.Path, "get_token"):
			data = map[string]any{"endpoint": "https://oss-cn-shenzhen.aliyuncs.com", "AccessKeyId": "fixture-ak", "AccessKeySecret": "fixture-secret", "SecurityToken": "fixture-sts", "expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
		case strings.Contains(r.URL.Path, "init"):
			inits++
			data = map[string]any{"status": 1, "bucket": "fixture-bucket", "object": "fixture/object", "callback": map[string]string{"callback": `{"callbackUrl":"https://fixture.invalid/callback"}`, "callback_var": `{"x:cid":"0","x:sha1":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`}}
		case strings.Contains(r.URL.Path, "files"):
			files := []any{}
			if registered {
				files = append(files, map[string]any{"fid": "fixture-id", "pid": "0", "fn": "file.bin", "fc": "1", "fs": 3, "sha1": strings.Repeat("A", 40)})
			}
			data = map[string]any{"count": len(files), "data": files}
		default:
			t.Fatalf("unexpected fixture API %s", r.URL.Path)
		}
		envelope := map[string]any{"state": true, "code": 0, "data": data}
		if strings.Contains(r.URL.Path, "files") {
			envelope = data.(map[string]any)
			envelope["state"] = true
			envelope["code"] = 0
		}
		for _, m := range mutate {
			m(r, envelope)
		}
		b, _ := json.Marshal(envelope)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(strings.NewReader(string(b))), Request: r}, nil
	})})
	return d, &registered, &inits
}
func postContext(req model.PostUploadRequest) context.Context {
	ctx := context.WithValue(context.Background(), conf.UserKey, &model.User{ID: 7, BasePath: "/", Permission: 8})
	return context.WithValue(ctx, model.PostUploadContextKey, req)
}
func TestPostDirectOpaqueRequiresExactListing(t *testing.T) {
	d, registered, inits := postFixture(t)
	req := model.PostUploadRequest{Stage: "init", SHA1: strings.Repeat("A", 40), PreSHA1: strings.Repeat("A", 40), Path: "/fixture"}
	initial, err := callPost(d, req)
	var value any = initial
	if err != nil {
		t.Fatal(err)
	}
	info := value.(*model.PostUploadInfo)
	if info.Stage != "upload" || info.Session == "" || info.Fields["key"] != "fixture/object" {
		t.Fatalf("bad init: %+v", info)
	}
	b, _ := json.Marshal(info)
	if strings.Contains(string(b), "fixture-secret") || strings.Contains(string(b), "callback_var") {
		t.Fatal("secret or unexpanded callback_var leaked")
	}
	req.Session = info.Session
	req.Stage = "status"
	value, err = d.GetDirectUploadInfo(postContext(req), "115Post", &Obj{Fid: "0", Fc: "0"}, "file.bin", 3)
	if err != nil || value.(*model.PostUploadInfo).Stage != "confirming" {
		t.Fatalf("opaque response cannot confirm: %v %v", value, err)
	}
	*registered = true
	value, err = d.GetDirectUploadInfo(postContext(req), "115Post", &Obj{Fid: "0", Fc: "0"}, "file.bin", 3)
	if err != nil || value.(*model.PostUploadInfo).Stage != "confirmed" || value.(*model.PostUploadInfo).FileID != "fixture-id" {
		t.Fatalf("listing not confirmed: %v %v", value, err)
	}
	if *inits != 1 {
		t.Fatal("status reinitialized upload")
	}
}

func TestPostDirectToolRequiresBoundMetadata(t *testing.T) {
	d := &Open115{}
	du, ok := any(d).(driver.DirectUploader)
	if !ok {
		t.Fatal("115 driver does not expose the whole-file POST direct tool")
	}
	tools := du.GetDirectUploadTools()
	if len(tools) != 1 || tools[0] != "115Post" {
		t.Fatalf("unexpected tools: %v", tools)
	}
	if _, err := du.GetDirectUploadInfo(context.Background(), "115Post", &Obj{Fid: "0", Fc: "0"}, "file.bin", 1); err == nil {
		t.Fatal("unbound metadata must fail closed")
	}
}
