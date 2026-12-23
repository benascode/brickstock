package app

import (
	"context"
	"errors"
	"log/slog"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
)

// work downloads everything the web process needs: catalog, pictures and
// instructions. There is only one worker at a time. With once it returns when
// there is nothing left to do, otherwise it waits for more.
func work(ctx context.Context, s *Store, catalog *Catalog, library *Library, once bool) error {
	// The lock and the notifications belong to one connection.
	connecting, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	conn, err := pgx.ConnectConfig(connecting, s.db.Config().ConnConfig)
	if err != nil {
		return err
	}
	defer func() { _ = conn.Close(context.WithoutCancel(ctx)) }()
	var first bool
	if err := conn.QueryRow(ctx, "SELECT pg_try_advisory_lock($1)", workerLock).Scan(&first); err != nil {
		return err
	}
	if !first {
		slog.Info("another worker is running")
		if once {
			return nil
		}
		if _, err := conn.Exec(ctx, "SELECT pg_advisory_lock($1)", workerLock); err != nil {
			return err
		}
	}
	if err := library.Clean(); err != nil {
		return err
	}
	if _, err := conn.Exec(ctx, "LISTEN "+notifyChannel); err != nil {
		return err
	}

	slog.Info("worker started")
	ctx, stop := context.WithCancelCause(ctx)
	var running sync.WaitGroup
	defer running.Wait()
	defer stop(nil)
	running.Go(func() {
		for {
			// Without the connection the lock is gone: stop at once.
			if _, err := conn.WaitForNotification(ctx); err != nil {
				stop(err)
				return
			}
			catalog.Wake()
			library.Wake()
		}
	})
	if once {
		err := workOnce(ctx, s, catalog, library)
		if ctx.Err() != nil {
			err = context.Cause(ctx)
		}
		return err
	}
	running.Go(func() { catalog.Run(ctx) })
	running.Go(func() { library.Run(ctx) })
	<-ctx.Done()
	return context.Cause(ctx)
}

func workOnce(ctx context.Context, s *Store, catalog *Catalog, library *Library) error {
	for {
		select {
		case <-catalog.wake: // this round does it
		default:
		}
		if !catalog.Work(ctx) {
			return errors.New("the work is not finished, see the log")
		}
		if err := library.Work(ctx); err != nil {
			return err
		}
		// Somebody may have added a set in the meantime.
		if sets, err := s.setsWithoutParts(ctx); err != nil || len(sets) == 0 && len(catalog.wake) == 0 {
			return err
		}
	}
}
