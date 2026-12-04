package _115_open

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
)

func basePostRequest() model.PostUploadRequest {
	return model.PostUploadRequest{Stage: "init", SHA1: strings.Repeat("A", 40), PreSHA1: strings.Repeat("A", 40), Path: "/fixture"}
}
func callPost(d *Open115, req model.PostUploadRequest) (*model.PostUploadInfo, error) {
	// v1 test IDs retain their behavioral assertions with the v2 handshake.
	initial := req.Stage == "init" && req.Session == ""
	if initial {
		prepare := req
		prepare.Stage = "prepare"
		info, err := callPost(d, prepare)
		if err != nil {
			return nil, err
		}
		if info.Stage != "prepared" {
			return nil, fmt.Errorf("already consumed")
		}
		req.Session = info.Session
	}
	v, e := d.GetDirectUploadInfo(postContext(req), "115Post", &Obj{Fid: "0", Fc: "0"}, "file.bin", 3)
	if e != nil {
		return nil, e
	}
	info := v.(*model.PostUploadInfo)
	if initial && info.Stage == "confirming" {
		return nil, fmt.Errorf("already consumed")
	}
	return info, nil
}
func TestPostChallengeToConfirmation(t *testing.T) {
	for _, status := range []int{6, 7, 8} {
		t.Run(fmt.Sprint(status), func(t *testing.T) {
			calls := 0
			d, registered, _ := postFixture(t, func(r *http.Request, e map[string]any) {
				if !strings.Contains(r.URL.Path, "init") {
					return
				}
				calls++
				_ = r.ParseForm()
				if calls == 1 {
					e["data"] = map[string]any{"status": status, "sign_key": "private-sign-key", "sign_check": "1-2"}
				} else {
					if r.Form.Get("sign_key") != "private-sign-key" || r.Form.Get("sign_val") != strings.Repeat("B", 40) {
						t.Fatal("challenge not bound to server sign key")
					}
					e["data"] = map[string]any{"status": 2}
				}
			})
			req := basePostRequest()
			info, err := callPost(d, req)
			if err != nil {
				t.Fatal(err)
			}
			if info.Stage != "challenge" || len(info.Range) != 2 || info.Range[0] != 1 || info.Range[1] != 2 {
				t.Fatalf("invalid range %+v", info)
			}
			b, _ := json.Marshal(info)
			if strings.Contains(string(b), "private-sign-key") {
				t.Fatal("sign key leaked")
			}
			req.Stage = "challenge"
			req.Session = info.Session
			req.RangeSHA1 = strings.Repeat("B", 40)
			info, err = callPost(d, req)
			if err != nil || info.Stage != "confirming" {
				t.Fatalf("status2 without listing must not succeed: %v %v", info, err)
			}
			*registered = true
			req.Stage = "status"
			info, err = callPost(d, req)
			if err != nil || info.Stage != "confirmed" {
				t.Fatalf("not confirmed: %v %v", info, err)
			}
			req.Stage = "challenge"
			if _, err = callPost(d, req); err == nil {
				t.Fatal("challenge replay accepted")
			}
		})
	}
}
func TestPostMalformedChallengeFailsClosed(t *testing.T) {
	for _, s := range []string{"", "-1-2", "2-1", "0-3", "1-2-3", "0-99999999999999999999", " 0-1", "0-0x2"} {
		t.Run(s, func(t *testing.T) {
			d, _, _ := postFixture(t, func(r *http.Request, e map[string]any) {
				if strings.Contains(r.URL.Path, "init") {
					e["data"] = map[string]any{"status": 7, "sign_key": "private-sign-key", "sign_check": s}
				}
			})
			if _, err := callPost(d, basePostRequest()); err == nil {
				t.Fatal("malicious range accepted")
			}
		})
	}
}
func TestPostCancelReadsBackAndKeepsReservation(t *testing.T) {
	for _, registered := range []bool{false, true} {
		t.Run(fmt.Sprint(registered), func(t *testing.T) {
			d, found, _ := postFixture(t)
			req := basePostRequest()
			info, err := callPost(d, req)
			if err != nil {
				t.Fatal(err)
			}
			req.Stage = "cancel"
			req.Session = info.Session
			*found = registered
			info, err = callPost(d, req)
			if err != nil {
				t.Fatal(err)
			}
			want := "unconfirmed"
			if registered {
				want = "confirmed"
			}
			if info.Stage != want {
				t.Fatalf("cancel=%s want %s", info.Stage, want)
			}
			*found = false
			if _, err = callPost(d, basePostRequest()); err == nil {
				t.Fatal("cancel released capability reservation before expiry")
			}
		})
	}
}
func TestPostPolicyExactBindings(t *testing.T) {
	d, _, _ := postFixture(t)
	info, err := callPost(d, basePostRequest())
	if err != nil {
		t.Fatal(err)
	}
	raw, err := base64.StdEncoding.DecodeString(info.Fields["policy"])
	if err != nil {
		t.Fatal(err)
	}
	var policy struct {
		Expiration time.Time         `json:"expiration"`
		Conditions []json.RawMessage `json:"conditions"`
	}
	if err = json.Unmarshal(raw, &policy); err != nil {
		t.Fatal(err)
	}
	bound := map[string]string{}
	sizeBound := false
	for _, condition := range policy.Conditions {
		var m map[string]string
		if json.Unmarshal(condition, &m) == nil {
			for k, v := range m {
				bound[k] = v
			}
			continue
		}
		if string(condition) == `["content-length-range",3,3]` {
			sizeBound = true
		}
	}
	if !sizeBound || policy.Expiration.After(time.Now().Add(5*time.Minute)) || policy.Expiration.Before(time.Now()) {
		t.Fatal("size or TTL not constrained")
	}
	for k, v := range info.Fields {
		if k == "policy" || k == "Signature" {
			continue
		}
		if bound[k] != v {
			t.Fatalf("unbound field %s", k)
		}
	}
	if bound["bucket"] != "fixture-bucket" || bound["x:cid"] != "0" {
		t.Fatal("bucket/callback vars not exact")
	}
}
func TestPostSessionIdentityLimitsAndExpiry(t *testing.T) {
	d, _, _ := postFixture(t)
	req := basePostRequest()
	info, err := callPost(d, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Session = info.Session
	req.Stage = "status"
	for _, field := range []string{"user", "base", "path", "name", "size", "sha1", "pre", "dir"} {
		t.Run(field, func(t *testing.T) {
			r := req
			user := &model.User{ID: 7, BasePath: "/", Permission: 8}
			name := "file.bin"
			size := int64(3)
			dir := &Obj{Fid: "0", Fc: "0"}
			switch field {
			case "user":
				user.ID = 8
			case "base":
				user.BasePath = "/other"
			case "path":
				r.Path = "/other"
			case "name":
				name = "other"
			case "size":
				size = 2
			case "sha1":
				r.SHA1 = strings.Repeat("B", 40)
			case "pre":
				r.PreSHA1 = strings.Repeat("B", 40)
			case "dir":
				dir.Fid = "other"
			}
			ctx := context.WithValue(postContext(r), conf.UserKey, user)
			if _, err := d.GetDirectUploadInfo(ctx, "115Post", dir, name, size); err == nil {
				t.Fatal("identity change accepted")
			}
		})
	}
	d.postSessions[info.Session].expires = time.Now().Add(-time.Second)
	if _, err := callPost(d, req); err == nil {
		t.Fatal("expired session accepted")
	}
}
func TestPostStorageMutationFailsClosed(t *testing.T) {
	d, _, _ := postFixture(t)
	req := basePostRequest()
	info, err := callPost(d, req)
	if err != nil {
		t.Fatal(err)
	}
	req.Stage = "status"
	req.Session = info.Session
	d.Storage.ID++
	if _, err := callPost(d, req); err == nil {
		t.Fatal("session survived storage identity mutation")
	}
}
func TestPostDelayedChallengePolicyExpiresBeforeSession(t *testing.T) {
	calls := 0
	d, _, _ := postFixture(t, func(r *http.Request, e map[string]any) {
		if strings.Contains(r.URL.Path, "init") {
			calls++
			if calls == 1 {
				e["data"] = map[string]any{"status": 7, "sign_key": "key", "sign_check": "0-1"}
			}
		}
	})
	req := basePostRequest()
	info, err := callPost(d, req)
	if err != nil {
		t.Fatal(err)
	}
	expires := time.Now().Add(2 * time.Minute)
	d.postSessions[info.Session].expires = expires
	req.Stage = "challenge"
	req.Session = info.Session
	req.RangeSHA1 = strings.Repeat("B", 40)
	info, err = callPost(d, req)
	if err != nil {
		t.Fatal(err)
	}
	raw, _ := base64.StdEncoding.DecodeString(info.Fields["policy"])
	var p struct {
		Expiration time.Time `json:"expiration"`
	}
	_ = json.Unmarshal(raw, &p)
	if !p.Expiration.Before(expires) {
		t.Fatal("policy outlives session/name reservation")
	}
}
func TestPostConcurrentNameReservation(t *testing.T) {
	d, _, inits := postFixture(t)
	var wg sync.WaitGroup
	var successes atomic.Int32
	for i := 0; i < 12; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if _, err := callPost(d, basePostRequest()); err == nil {
				successes.Add(1)
			}
		}()
	}
	wg.Wait()
	if successes.Load() != 1 || *inits != 1 {
		t.Fatalf("duplicate init: successes=%d inits=%d", successes.Load(), *inits)
	}
}
func TestPostWrongRegistrationAndExistingNameRejected(t *testing.T) {
	for _, field := range []string{"fs", "sha1", "fc", "pid"} {
		t.Run(field, func(t *testing.T) {
			d, registered, _ := postFixture(t, func(r *http.Request, e map[string]any) {
				if strings.Contains(r.URL.Path, "files") {
					rows := e["data"].([]any)
					if len(rows) > 0 {
						f := rows[0].(map[string]any)
						switch field {
						case "fs":
							f[field] = 4
						case "sha1":
							f[field] = strings.Repeat("B", 40)
						case "fc":
							f[field] = "0"
						case "pid":
							f[field] = "elsewhere"
						}
					}
				}
			})
			req := basePostRequest()
			info, err := callPost(d, req)
			if err != nil {
				t.Fatal(err)
			}
			*registered = true
			req.Stage = "status"
			req.Session = info.Session
			if _, err := callPost(d, req); err == nil {
				t.Fatal("wrong registration accepted")
			}
		})
	}
	d, registered, inits := postFixture(t)
	*registered = true
	if _, err := callPost(d, basePostRequest()); err == nil || *inits != 0 {
		t.Fatal("existing name allowed")
	}
}
func TestPostSessionCountBound(t *testing.T) {
	d, _, _ := postFixture(t)
	for i := 0; i < 9; i++ {
		req := basePostRequest()
		req.Stage = "prepare"
		_, err := d.GetDirectUploadInfo(postContext(req), "115Post", &Obj{Fid: "0", Fc: "0"}, fmt.Sprintf("file-%d", i), 3)
		if i < 8 && err != nil {
			t.Fatal(err)
		}
		if i == 8 && err == nil {
			t.Fatal("per-user session bound missing")
		}
	}
}
