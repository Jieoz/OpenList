package _115_open

import (
	"encoding/json"
	"io"
	"net/http"
	"strings"
	"testing"
	"time"

	sdk "github.com/OpenListTeam/115-sdk-go"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

// resumeFixture mirrors postFixture with a /open/upload/resume case and a
// pick_code on init, so resume flows run against the real SDK client.
func resumeFixture(t *testing.T, initMutate ...func(map[string]any)) (*Open115, *int, *int) {
	t.Helper()
	resumes := 0
	inits := 0
	d := &Open115{Storage: model.Storage{ID: 42, MountPath: "/fixture"}, Addition: Addition{PageSize: 200}}
	d.client = sdk.New().SetHttpClient(&http.Client{Transport: postFixtureTransport(func(r *http.Request) (*http.Response, error) {
		_ = r.ParseForm()
		var data any
		switch {
		case strings.Contains(r.URL.Path, "get_token"):
			data = map[string]any{"endpoint": "https://oss-cn-shenzhen.aliyuncs.com", "AccessKeyId": "fixture-ak", "AccessKeySecret": "fixture-secret", "SecurityToken": "fixture-sts", "expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
		case strings.Contains(r.URL.Path, "resume"):
			resumes++
			if r.Form.Get("pick_code") != "pc-fixture" || r.Form.Get("fileid") != strings.Repeat("A", 40) || r.Form.Get("file_size") != "3" || r.Form.Get("target") != "U_1_0" {
				t.Fatalf("resume request not bound to the upload identity: %+v", r.Form)
			}
			data = map[string]any{"pick_code": "pc-fixture", "target": "U_1_0", "version": "1.0", "bucket": "fixture-bucket", "object": "fixture/object-resumed", "callback": map[string]string{"callback": `{"callbackUrl":"https://fixture.invalid/callback"}`, "callback_var": `{"x:cid":"0","x:sha1":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`}}
		case strings.Contains(r.URL.Path, "init"):
			inits++
			data = map[string]any{"status": 1, "pick_code": "pc-fixture", "bucket": "fixture-bucket", "object": "fixture/object", "callback": map[string]string{"callback": `{"callbackUrl":"https://fixture.invalid/callback"}`, "callback_var": `{"x:cid":"0","x:sha1":"AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA"}`}}
			for _, m := range initMutate {
				m(data.(map[string]any))
			}
		case strings.Contains(r.URL.Path, "files"):
			data = map[string]any{"count": 0, "data": []any{}}
		default:
			t.Fatalf("unexpected fixture API %s", r.URL.Path)
		}
		envelope := map[string]any{"state": true, "code": 0, "data": data}
		if strings.Contains(r.URL.Path, "files") {
			envelope = data.(map[string]any)
			envelope["state"] = true
			envelope["code"] = 0
		}
		return jsonEnvelope(t, envelope)
	})})
	return d, &resumes, &inits
}

func jsonEnvelope(t *testing.T, envelope map[string]any) (*http.Response, error) {
	t.Helper()
	b, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	return &http.Response{StatusCode: 200, Body: io.NopCloser(strings.NewReader(string(b))), Header: http.Header{"Content-Type": []string{"application/json"}}}, nil
}

func resumeRequest(session string) model.PostUploadRequest {
	req := basePostRequest()
	req.Stage = "resume"
	req.Session = session
	return req
}

func TestPostResumeReissuesPolicy(t *testing.T) {
	d, resumes, inits := resumeFixture(t)
	info, err := callPost(d, basePostRequest())
	if err != nil {
		t.Fatal(err)
	}
	if info.Stage != "upload" {
		t.Fatalf("init did not reach upload stage: %+v", info)
	}
	r1, err := callPost(d, resumeRequest(info.Session))
	if err != nil {
		t.Fatal(err)
	}
	if r1.Stage != "upload" || r1.UploadURL == "" || r1.Fields == nil || r1.Deadline == 0 {
		t.Fatalf("resume did not reissue an upload policy: %+v", r1)
	}
	if r1.Fields["policy"] == "" || r1.Fields["Signature"] == "" || r1.Fields["key"] != "fixture/object-resumed" {
		t.Fatalf("resume fields are not a fresh signed policy: %+v", r1.Fields)
	}
	if r1.Session != info.Session {
		t.Fatalf("resume returned a foreign session %q != %q", r1.Session, info.Session)
	}
	if *resumes != 1 || *inits != 1 {
		t.Fatalf("unexpected upstream calls: resumes=%d inits=%d", *resumes, *inits)
	}
	// Second resume is within budget.
	if _, err := callPost(d, resumeRequest(info.Session)); err != nil {
		t.Fatal(err)
	}
	if *resumes != 2 {
		t.Fatalf("second resume did not reach upstream: %d", *resumes)
	}
	// Third resume exceeds the budget.
	_, err = callPost(d, resumeRequest(info.Session))
	if err == nil || !strings.Contains(err.Error(), "resume budget exhausted") {
		t.Fatalf("third resume should exhaust the budget, got %v", err)
	}
}

func TestPostResumeRejectedBeforeInit(t *testing.T) {
	d, _, _ := resumeFixture(t)
	req := basePostRequest()
	req.Stage = "prepare"
	prepared, err := callPost(d, req)
	if err != nil {
		t.Fatal(err)
	}
	_, err = callPost(d, resumeRequest(prepared.Session))
	if err == nil || !strings.Contains(err.Error(), "invalid or expired 115 direct upload request") {
		t.Fatalf("resume before init must be refused, got %v", err)
	}
}

func TestPostInitDefiniteErrorSurfaces(t *testing.T) {
	d, _, _ := resumeFixture(t, func(data map[string]any) {
		// Replace the whole data envelope with a business failure.
	})
	// Use a fixture whose init answers state:false with a business code.
	d2, _, _ := businessErrorFixture(t)
	info, err := callPost(d2, basePostRequest())
	if err == nil {
		t.Fatalf("expected a surfaced init error, got %+v", info)
	}
	if !strings.Contains(err.Error(), "upload init") || !strings.Contains(err.Error(), "998") || !strings.Contains(err.Error(), "system busy") {
		t.Fatalf("definite upstream error not surfaced with stage and code: %v", err)
	}
	_ = d
	_ = info
}

func businessErrorFixture(t *testing.T) (*Open115, *int, *int) {
	t.Helper()
	inits := 0
	d := &Open115{Storage: model.Storage{ID: 42, MountPath: "/fixture"}, Addition: Addition{PageSize: 200}}
	d.client = sdk.New().SetHttpClient(&http.Client{Transport: postFixtureTransport(func(r *http.Request) (*http.Response, error) {
		var data any
		switch {
		case strings.Contains(r.URL.Path, "get_token"):
			data = map[string]any{}
		case strings.Contains(r.URL.Path, "init"):
			inits++
			return jsonEnvelope(t, map[string]any{"state": false, "code": 998, "message": "system busy"})
		case strings.Contains(r.URL.Path, "files"):
			data = map[string]any{"count": 0, "data": []any{}, "state": true, "code": 0}
			return jsonEnvelope(t, data.(map[string]any))
		default:
			t.Fatalf("unexpected fixture API %s", r.URL.Path)
		}
		return jsonEnvelope(t, map[string]any{"state": true, "code": 0, "data": data})
	})})
	return d, &inits, &inits
}

func TestPostInitRejectedStatusSurfaces(t *testing.T) {
	d, _, _ := resumeFixture(t, func(data map[string]any) {
		data["status"] = 4
		delete(data, "bucket")
	})
	_, err := callPost(d, basePostRequest())
	if err == nil || !strings.Contains(err.Error(), "status 4") {
		t.Fatalf("unmapped init status must surface its status number, got %v", err)
	}
}

func TestPostErrFormat(t *testing.T) {
	wrapped := postErr("upload get_token", &sdk.Error{Code: 40140125, Message: "access_token 无效"})
	if !strings.Contains(wrapped.Error(), "upload get_token") || !strings.Contains(wrapped.Error(), "40140125") || !strings.Contains(wrapped.Error(), "access_token 无效") {
		t.Fatalf("SDK error must keep stage, code and message: %v", wrapped)
	}
	plain := postErr("rate limit", contextCanceled())
	if !strings.Contains(plain.Error(), "115 rate limit") || !strings.Contains(plain.Error(), "canceled") {
		t.Fatalf("non-SDK error must keep stage and cause: %v", plain)
	}
	if !postDefinite(&sdk.Error{Code: 1}) || postDefinite(contextCanceled()) {
		t.Fatal("postDefinite misclassifies errors")
	}
}

func TestPostPolicyDeadlineClamped(t *testing.T) {
	token := &sdk.UploadGetTokenResp{Endpoint: "https://oss-cn-shenzhen.aliyuncs.com", AccessKeyId: "k", AccessKeySecret: "s", SecurityToken: "t", Expiration: time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}
	init := &sdk.UploadInitResp{}
	if err := json.Unmarshal([]byte(`{"bucket":"fixture-bucket","object":"fixture/object","callback":{"callback":"{\"callbackUrl\":\"https://fixture.invalid/callback\"}","callback_var":"{\"x:cid\":\"0\"}"}}`), init); err != nil {
		t.Fatal(err)
	}
	now := time.Now()
	info, err := postPolicy(token, init, 3, now)
	if err != nil {
		t.Fatal(err)
	}
	if info.Deadline <= now.Add(4*time.Minute).Unix() || info.Deadline > now.Add(6*time.Minute).Unix() {
		t.Fatalf("deadline must be the clamped 5-minute signing window, got %d (now=%d)", info.Deadline, now.Unix())
	}
}

func contextCanceled() error {
	return errCanceled("context canceled")
}

type errCanceled string

func (e errCanceled) Error() string { return string(e) }
