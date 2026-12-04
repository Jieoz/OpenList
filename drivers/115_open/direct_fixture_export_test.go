package _115_open

import (
	sdk "github.com/OpenListTeam/115-sdk-go"
	"github.com/OpenListTeam/OpenList/v4/internal/model"
	"time"
)

// Test-only bridge export: compiled only by go test, never production binaries.
func NewPostTestDriver(storage model.Storage, client *sdk.Client) *Open115 {
	return &Open115{Storage: storage, Addition: Addition{PageSize: 200}, client: client}
}

// Reset only fixture sessions under their existing mutex; do not replace the
// driver pointer while CreateStorage's read-only hooks may still inspect it.
func ResetPostTestSessions(d *Open115) {
	d.postMu.Lock()
	defer d.postMu.Unlock()
	d.postSessions = nil
}
func PostTestSessionCount(d *Open115) int {
	d.postMu.Lock()
	defer d.postMu.Unlock()
	return len(d.postSessions)
}
func ExpirePostTestSessions(d *Open115) {
	d.postMu.Lock()
	defer d.postMu.Unlock()
	for _, s := range d.postSessions {
		s.expires = time.Now().Add(-time.Second)
	}
}
