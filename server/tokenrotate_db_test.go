package server

import (
	"context"
	"net/http"
	"sync"
	"testing"
	"time"

	"go.uber.org/zap"

	"github.com/andrewmyhre/huddle/db"
	"github.com/andrewmyhre/huddle/db/sqlc"
)

const trdbAdmin = "820000000000000000001"

// Two rotations of one token racing over the real test Postgres (IMM-2842):
// the row lock serializes them, so exactly one answers 201, the other 409,
// and the install has exactly one replacement. Runs only where
// HUDDLE_TEST_DATABASE_URL is set (CI).
func TestConcurrentRotationsLeaveOneReplacement(t *testing.T) {
	t.Parallel()
	ctx := context.Background()
	pool := testDBPool(t)
	e, err := db.NewEnforcer(ctx, pool, trdbAdmin)
	if err != nil {
		t.Fatal(err)
	}
	q := sqlc.New(pool)
	authz := CasbinAuthorizer{Enforcer: e, Personal: db.NoPersonalDomains{}}
	api := NewInstallTokenAPI(q, zap.NewNop()).WithAuthorizer(authz).WithPool(pool)
	now := time.Now()
	if _, _, err := db.MintTokenWith(ctx, q, db.InstallTokenTarget(), "race", "", []string{"Users: Read"}, trdbAdmin, now.Add(48*time.Hour), now); err != nil {
		t.Fatal(err)
	}
	list, err := q.ListInstallTokens(ctx)
	if err != nil || len(list) != 1 {
		t.Fatalf("seed = %+v, %v", list, err)
	}
	id := list[0].ID
	rctx := noteRequestSession(ctx, &Session{UserID: trdbAdmin})
	const racers = 4
	codes := make([]int, racers)
	var wg sync.WaitGroup
	start := make(chan struct{})
	for i := range codes {
		wg.Add(1)
		go func() {
			defer wg.Done()
			<-start
			_, err := api.Rotate(rctx, &RotateInstallTokenInput{TokenID: uuidString(id)})
			codes[i] = http.StatusCreated
			if err != nil {
				codes[i] = itStatus(err)
			}
		}()
	}
	close(start)
	wg.Wait()
	created, conflicts := 0, 0
	for _, c := range codes {
		switch c {
		case http.StatusCreated:
			created++
		case http.StatusConflict:
			conflicts++
		}
	}
	if created != 1 || conflicts != racers-1 {
		t.Errorf("codes = %v, want one 201 and %d 409s", codes, racers-1)
	}
	after, err := q.ListInstallTokens(ctx)
	if err != nil || len(after) != 2 {
		t.Errorf("install tokens after = %d (%v), want the old one and exactly one replacement", len(after), err)
	}
}
