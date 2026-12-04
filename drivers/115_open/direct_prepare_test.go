package _115_open

import (
	"context"
	"fmt"
	"github.com/OpenListTeam/OpenList/v4/internal/conf"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"strings"
	"testing"
	"time"
)

func TestPostPrepareRecoverAndConsumeOnce(t *testing.T) {
	d, found, inits := postFixture(t)
	req := basePostRequest()
	req.Stage = "prepare"
	first, err := callPost(d, req)
	if err != nil || first.Stage != "prepared" || first.Session == "" || *inits != 0 {
		t.Fatalf("pure prepare missing: %+v %v inits=%d", first, err, *inits)
	}
	again, err := callPost(d, req)
	if err != nil || again.Session != first.Session || len(d.postSessions) != 1 || *inits != 0 {
		t.Fatal("lost prepare cannot recover same reservation", again, err)
	}
	req.Stage = "init"
	req.Session = first.Session
	info, err := callPost(d, req)
	if err != nil || info.Stage != "upload" || *inits != 1 {
		t.Fatal("prepared init failed", info, err)
	}
	again, err = callPost(d, req)
	if err != nil || again.Stage != "confirming" || len(again.Fields) != 0 || *inits != 1 {
		t.Fatal("init replay repeated capability", again, err)
	}
	req.Stage = "prepare"
	req.Session = ""
	again, err = callPost(d, req)
	if err != nil || again.Session != first.Session || again.Stage != "confirming" || *inits != 1 {
		t.Fatal("repeat prepare restarted init", again, err)
	}
	*found = true
	req.Stage = "status"
	req.Session = first.Session
	info, err = callPost(d, req)
	if err != nil || info.Stage != "confirmed" || *inits != 1 {
		t.Fatal("known session cannot recover", info, err)
	}
}

func TestPostPrepareIdentityQuotaAndExpiry(t *testing.T) {
	d, _, inits := postFixture(t)
	req := basePostRequest()
	req.Stage = "prepare"
	first, err := callPost(d, req)
	if err != nil {
		t.Fatal(err)
	}
	for _, field := range []string{"user", "path", "hash", "size", "name"} {
		t.Run(field, func(t *testing.T) {
			r := req
			u := &model.User{ID: 7, BasePath: "/", Permission: 8}
			name := "file.bin"
			size := int64(3)
			switch field {
			case "user":
				u.ID++
			case "path":
				r.Path = "/else"
			case "hash":
				r.SHA1 = strings.Repeat("B", 40)
			case "size":
				size = 2
			case "name":
				r.Session = first.Session
				name = "else"
			}
			ctx := context.WithValue(postContext(r), conf.UserKey, u)
			if _, e := d.GetDirectUploadInfo(ctx, "115Post", &Obj{Fid: "0", Fc: "0"}, name, size); e == nil {
				t.Fatal("recovery changed binding")
			}
		})
	}
	for i := 0; i < 7; i++ {
		if _, e := d.GetDirectUploadInfo(postContext(req), "115Post", &Obj{Fid: "0", Fc: "0"}, fmt.Sprint(i), 3); e != nil {
			t.Fatal(e)
		}
	}
	if _, e := d.GetDirectUploadInfo(postContext(req), "115Post", &Obj{Fid: "0", Fc: "0"}, "ninth", 3); e == nil {
		t.Fatal("quota bypass")
	}
	again, e := callPost(d, req)
	if e != nil || again.Session != first.Session {
		t.Fatal("lost response cannot recover at full quota")
	}
	d.postSessions[first.Session].expires = time.Now().Add(-time.Second)
	stale := req
	stale.Session = first.Session
	stale.Stage = "init"
	if _, e = callPost(d, stale); e == nil {
		t.Fatal("expired handle accepted")
	}
	if _, e = d.GetDirectUploadInfo(postContext(req), "115Post", &Obj{Fid: "0", Fc: "0"}, "ninth", 3); e != nil {
		t.Fatal("pure preparation cannot recover after quota expires", e)
	}
	if *inits != 0 {
		t.Fatal("prepare mutated provider")
	}
}

func TestPostInitRequiresPreparedHandle(t *testing.T) {
	d, _, inits := postFixture(t)
	v, err := d.GetDirectUploadInfo(postContext(basePostRequest()), "115Post", &Obj{Fid: "0", Fc: "0"}, "file.bin", 3)
	if err == nil || v != nil || *inits != 0 {
		t.Fatalf("unrecoverable init accepted: %v %v %d", v, err, *inits)
	}

}
