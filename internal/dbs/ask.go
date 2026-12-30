package dbs

import (
	"context"
	"sync"
	"time"

	"github.com/ridoysheikh/syncloud/internal/store"
)

// askFor bounds one round of questions to a database's members.
const askFor = 3 * time.Second

// askAll puts a question to every running member of kind at once, so that
// those that do not answer (a dead server, a cut region) take no time from
// the one that does. The answers are by member ID.
func askAll[T any](ctx context.Context, members []store.DatabaseMember, kind string, ask func(context.Context, store.DatabaseMember) (T, error)) (map[string]T, map[string]error) {
	ctx, cancel := context.WithTimeout(ctx, askFor)
	defer cancel()
	var mu sync.Mutex
	var wg sync.WaitGroup
	got, failed := map[string]T{}, map[string]error{}
	for _, mb := range members {
		if mb.Kind != kind || mb.IP == "" || mb.State != store.TaskRunning {
			continue
		}
		wg.Add(1)
		go func() {
			defer wg.Done()
			v, err := ask(ctx, mb)
			mu.Lock()
			defer mu.Unlock()
			if err != nil {
				failed[mb.ID] = err
			} else {
				got[mb.ID] = v
			}
		}()
	}
	wg.Wait()
	return got, failed
}
