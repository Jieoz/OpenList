package handles

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/OpenListTeam/OpenList/v4/drivers/local"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/db"
	"github.com/OpenListTeam/OpenList/v4/internal/driver"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"github.com/OpenListTeam/OpenList/v4/internal/op"
	"github.com/gin-gonic/gin"
	"github.com/glebarez/sqlite"
	"gorm.io/gorm"
)

// Fixture only: production handler/fs/op path, inert local storage, no cloud.
type postRouteFixture struct {
	local.Local
	calls     int
	received  model.PostUploadRequest
	fail      bool
	otherTool bool
}

func (d *postRouteFixture) Config() driver.Config {
	c := d.Local.Config()
	c.Name = "Post route fixture"
	return c
}
func (d *postRouteFixture) GetDirectUploadTools() []string {
	if d.otherTool {
		return []string{"HttpDirect"}
	}
	return []string{"115Post"}
}
func (d *postRouteFixture) GetDirectUploadInfo(ctx context.Context, _ string, _ model.Obj, _ string, _ int64) (any, error) {
	d.calls++
	req, ok := ctx.Value(model.PostUploadContextKey).(model.PostUploadRequest)
	if !ok {
		return nil, errors.New("control metadata missing")
	}
	d.received = req
	if d.fail {
		return nil, errors.New("fixture SECRET https://signed.invalid/?policy=PRIVATE")
	}
	return &model.PostUploadInfo{Stage: "confirmed", Session: req.Session, FileID: "fixture"}, nil
}
func setupPostRoute(t *testing.T) (*postRouteFixture, *model.User, string, *gin.Engine) {
	t.Helper()
	gin.SetMode(gin.TestMode)
	database, e := gorm.Open(sqlite.Open("file:"+t.Name()+"?mode=memory&cache=shared"), &gorm.Config{})
	if e != nil {
		t.Fatal(e)
	}
	conf.Conf = conf.DefaultConfig(t.TempDir())
	db.Init(database)
	root := t.TempDir()
	d := &postRouteFixture{}
	op.RegisterDriver(func() driver.Driver { return d })
	addition, _ := json.Marshal(map[string]string{"root_folder_path": root})
	if _, e = op.CreateStorage(context.Background(), model.Storage{Driver: "Post route fixture", MountPath: "/post-fixture", Addition: string(addition)}); e != nil {
		t.Fatal(e)
	}
	user := &model.User{ID: 101, BasePath: "/post-fixture", Permission: 8}
	router := gin.New()
	router.Use(func(c *gin.Context) {
		c.Request = c.Request.WithContext(context.WithValue(c.Request.Context(), conf.UserKey, user))
		c.Next()
	})
	router.POST("/api/fs/get_direct_upload_info", FsGetDirectUploadInfo)
	return d, user, root, router
}
func postRoute(t *testing.T, router *gin.Engine, changes map[string]any) map[string]any {
	t.Helper()
	body := map[string]any{"path": "/", "file_name": "new.bin", "file_size": 3, "tool": "115Post", "stage": "init", "sha1": strings.Repeat("A", 40), "pre_sha1": strings.Repeat("A", 40)}
	for k, v := range changes {
		body[k] = v
	}
	b, _ := json.Marshal(body)
	r := httptest.NewRequest(http.MethodPost, "/api/fs/get_direct_upload_info", bytes.NewReader(b))
	r.Header.Set("Content-Type", "application/json")
	w := httptest.NewRecorder()
	router.ServeHTTP(w, r)
	var out map[string]any
	if e := json.Unmarshal(w.Body.Bytes(), &out); e != nil {
		t.Fatalf("bad response: %s", w.Body.String())
	}
	return out
}
func TestPostRouteMountAndCache(t *testing.T) {
	d, _, root, router := setupPostRoute(t)
	if err := os.Mkdir(filepath.Join(root, "sub"), 0700); err != nil {
		t.Fatal(err)
	}
	if _, err := op.List(context.Background(), d, "/sub", model.ListArgs{}); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "sub", "new.bin"), []byte("abc"), 0600); err != nil {
		t.Fatal(err)
	}
	if out := postRoute(t, router, map[string]any{"path": "/sub", "stage": "status", "session": "fixture"}); out["code"] != float64(200) {
		t.Fatal(out)
	}
	files, err := op.List(context.Background(), d, "/sub", model.ListArgs{})
	if err != nil || len(files) != 1 {
		t.Fatalf("confirmation did not invalidate directory cache: %v %v", files, err)
	}
	addition, _ := json.Marshal(map[string]string{"root_folder_path": t.TempDir()})
	if _, err := op.CreateStorage(context.Background(), model.Storage{Driver: "Local", MountPath: "/post-fixture/mounted", Addition: string(addition)}); err != nil {
		t.Fatal(err)
	}
	before := d.calls
	if out := postRoute(t, router, map[string]any{"file_name": "mounted"}); out["code"] == float64(200) || d.calls != before {
		t.Fatal("cross-mount destination accepted")
	}
	d.otherTool = true
	if out := postRoute(t, router, nil); out["code"] == float64(200) || d.calls != before {
		t.Fatal("115 POST dispatched to another direct tool")
	}
}

func TestPostRouteMetadataAndPermissions(t *testing.T) {
	d, user, root, router := setupPostRoute(t)
	for _, stage := range []string{"prepare", "init", "challenge", "status", "cancel"} {
		payload := map[string]any{"stage": stage}
		if stage != "init" {
			payload["session"] = "fixture-session"
		}
		out := postRoute(t, router, payload)
		if out["code"] != float64(200) || d.received.Stage != stage || d.received.Path != "/post-fixture" {
			t.Fatalf("control stage %s: %v %+v", stage, out, d.received)
		}
	}
	for _, stage := range []string{"prepare", "init", "challenge", "status", "cancel"} {
		user.Permission = 0
		before := d.calls
		out := postRoute(t, router, map[string]any{"stage": stage, "session": "fixture-session"})
		if out["code"] == float64(200) || d.calls != before {
			t.Fatalf("permission bypass for %s: %v", stage, out)
		}
	}
	user.Permission = 8
	before := d.calls
	for _, p := range []map[string]any{{"file_size": 4294967297}, {"file_size": -1}, {"file_name": "../bad"}, {"file_name": "a/b"}, {"path": "/missing"}, {"stage": "evil"}, {"sha1": "BAD"}} {
		if out := postRoute(t, router, p); out["code"] == float64(200) {
			t.Fatalf("accepted invalid input: %v", p)
		}
	}
	if d.calls != before {
		t.Fatal("invalid request reached driver")
	}
	// The exact cap must pass validation and reach the driver.
	if out := postRoute(t, router, map[string]any{"file_size": 4294967296}); out["code"] != float64(200) {
		t.Fatalf("rejected 4 GiB boundary: %v", out)
	}
	if _, err := os.Stat(filepath.Join(root, "missing")); !os.IsNotExist(err) {
		t.Fatal("POST control created missing directory")
	}
	d.fail = true
	out := postRoute(t, router, nil)
	b, _ := json.Marshal(out)
	if strings.Contains(string(b), "SECRET") || strings.Contains(string(b), "signed.invalid") {
		t.Fatalf("upstream secret leaked: %s", b)
	}
}
