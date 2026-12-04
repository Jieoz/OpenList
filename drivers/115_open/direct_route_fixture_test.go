package _115_open_test

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	sdk "github.com/OpenListTeam/115-sdk-go"
	open "github.com/OpenListTeam/OpenList/v4/drivers/115_open"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/errs"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/OpenListTeam/OpenList/v4/server/handles"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// TEST ONLY: stdio bridge, no listener/network/credentials. Real Gin/fs/op and
// Open115 control/List/SDK, synthetic directory resolution and SDK transport.
type postBridgeDriver struct {
	*open.Open115
	paths            map[string]string
	seenPath, seenID string
}

func (d *postBridgeDriver) Config() driver.Config {
	c := d.Open115.Config()
	c.Name = "POST stdio fixture"
	return c
}
func (d *postBridgeDriver) Init(context.Context) error { return nil }
func (d *postBridgeDriver) Get(_ context.Context, p string) (model.Obj, error) {
	if id, ok := d.paths[p]; ok {
		return &open.Obj{Fid: id, Fc: "0", Fn: filepath.Base(p)}, nil
	}
	return nil, errs.ObjectNotFound
}
func (d *postBridgeDriver) GetDirectUploadInfo(ctx context.Context, tool string, dir model.Obj, name string, size int64) (any, error) {
	d.seenPath = ctx.Value(model.PostUploadContextKey).(model.PostUploadRequest).Path
	d.seenID = dir.GetID()
	return d.Open115.GetDirectUploadInfo(ctx, tool, dir, name, size)
}

type postFixtureTransport func(*http.Request) (*http.Response, error)

func (f postFixtureTransport) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }
func TestPostControllerRouteFixture(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Fatal(err)
	}
	script, err := filepath.Abs("../../../OpenList-Frontend/src/pages/home/uploads/post-route-fixture.mjs")
	if err != nil {
		t.Fatal(err)
	}
	gin.SetMode(gin.TestMode)
	database, err := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if err != nil {
		t.Fatal(err)
	}
	conf.Conf = conf.DefaultConfig(t.TempDir())
	db.Init(database)
	d := &postBridgeDriver{Open115: open.NewPostTestDriver(model.Storage{}, nil), paths: map[string]string{"/folder": "folder-id", "/100%": "percent-id", "/literal%41": "encoded-id", "/literalA": "adjacent-id", "/literal%2F": "slash-id", "/literal": "literal-id", "/中文+目录": "unicode-id"}}
	rows := map[string][]any{}
	inits, tokens := 0, 0
	mode := ""
	listBroken := false
	client := sdk.New().SetHttpClient(&http.Client{Transport: postFixtureTransport(func(r *http.Request) (*http.Response, error) {
		var out map[string]any
		switch r.URL.Path {
		case "/open/ufile/files":
			if listBroken {
				return nil, errors.New("fixture list unavailable")
			}
			list := rows[r.URL.Query().Get("cid")]
			if list == nil {
				list = []any{}
			}
			out = map[string]any{"state": true, "code": 0, "count": len(list), "data": list}
		case "/open/upload/init":
			inits++
			_ = r.ParseForm()
			dir := strings.TrimPrefix(r.Form.Get("target"), "U_1_")
			if mode != "body" {
				rows[dir] = append(rows[dir], map[string]any{"fid": "registered-id", "pid": dir, "fn": r.Form.Get("file_name"), "fc": "1", "fs": 3, "sha1": r.Form.Get("fileid")})
			}
			if mode == "server-error" {
				listBroken = true
				return nil, errors.New("fixture init response unavailable")
			}
			if mode == "body" {
				out = map[string]any{"state": true, "code": 0, "data": map[string]any{"status": 1, "bucket": "fixture-bucket", "object": "fixture/object", "callback": map[string]string{"callback": `{"callbackUrl":"https://fixture.invalid/callback"}`, "callback_var": `{"x:cid":"fixture"}`}}}
			} else {
				out = map[string]any{"state": true, "code": 0, "data": map[string]any{"status": 2}}
			}
		case "/open/upload/get_token":
			tokens++
			out = map[string]any{"state": true, "code": 0, "data": map[string]any{"endpoint": "https://oss-cn-shenzhen.aliyuncs.com", "AccessKeyId": "fixture-ak", "AccessKeySecret": "fixture-secret", "SecurityToken": "fixture-sts", "expiration": time.Now().Add(time.Hour).UTC().Format(time.RFC3339)}}
		default:
			return nil, errors.New("fixture forbids all other endpoints")
		}
		b, _ := json.Marshal(out)
		return &http.Response{StatusCode: 200, Header: http.Header{"Content-Type": []string{"application/json"}}, Body: io.NopCloser(bytes.NewReader(b)), Request: r}, nil
	})})
	d.Open115 = open.NewPostTestDriver(model.Storage{}, client)
	op.RegisterDriver(func() driver.Driver { return d })
	_, err = op.CreateStorage(context.Background(), model.Storage{Driver: "POST stdio fixture", MountPath: "/bridge", Addition: `{"root_folder_id":"0","page_size":200}`})
	if err != nil {
		t.Fatal(err)
	}
	d.PageSize = 200
	user := &model.User{ID: 711, BasePath: "/bridge", Permission: 8}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), conf.UserKey, user))
		c.Next()
	})
	router.POST("/api/fs/get_direct_upload_info", handles.FsGetDirectUploadInfo)
	ctx, cancel := context.WithTimeout(context.Background(), 90*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, node, script)
	cmd.Env = os.Environ()
	stdin, _ := cmd.StdinPipe()
	stdout, _ := cmd.StdoutPipe()
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	if err = cmd.Start(); err != nil {
		t.Fatal(err)
	}
	scan := bufio.NewScanner(stdout)
	scan.Buffer(make([]byte, 4096), 1024*1024)
	for scan.Scan() {
		var msg struct {
			Op         string         `json:"op"`
			Body       map[string]any `json:"body"`
			Mode       string         `json:"mode"`
			Permission int32          `json:"permission"`
		}
		if err = json.Unmarshal(scan.Bytes(), &msg); err != nil {
			t.Fatal(err)
		}
		var response any
		switch msg.Op {
		case "reset":
			open.ResetPostTestSessions(d.Open115)
			rows = map[string][]any{}
			inits = 0
			tokens = 0
			mode = msg.Mode
			listBroken = false
			user.Permission = 8
			d.seenPath = ""
			d.seenID = ""
			response = map[string]any{"ok": true}
		case "permission":
			user.Permission = msg.Permission
			response = map[string]any{"ok": true}
		case "expire":
			open.ExpirePostTestSessions(d.Open115)
			response = map[string]any{"ok": true}
		case "recover":
			listBroken = false
			response = map[string]any{"ok": true}
		case "metrics":
			response = map[string]any{"inits": inits, "tokens": tokens, "sessions": open.PostTestSessionCount(d.Open115), "path": d.seenPath, "dir": d.seenID}
		case "control":
			b, _ := json.Marshal(msg.Body)
			r := httptest.NewRequest("POST", "/api/fs/get_direct_upload_info", bytes.NewReader(b))
			r.Header.Set("Content-Type", "application/json")
			r.Header.Set("Overwrite", "false")
			w := httptest.NewRecorder()
			router.ServeHTTP(w, r)
			if err = json.Unmarshal(w.Body.Bytes(), &response); err != nil {
				t.Fatal(err)
			}
		default:
			t.Fatal("unknown fixture command", msg.Op)
		}
		b, _ := json.Marshal(response)
		if _, err = stdin.Write(append(b, '\n')); err != nil {
			t.Fatal(err)
		}
	}
	stdin.Close()
	if err = cmd.Wait(); err != nil {
		t.Fatalf("real controller/adapter→Gin/fs/op/115 fixture failed: %v\n%s", err, stderr.String())
	}
	if err = scan.Err(); err != nil {
		t.Fatal(err)
	}
	t.Log(stderr.String())
}
