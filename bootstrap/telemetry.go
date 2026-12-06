package bootstrap

import (
	"context"
	"time"

	"github.com/fletchhq/fletch"
	"github.com/fletchhq/fletch/quiver"
	"github.com/fletchhq/pulse"
	pulsenock "github.com/fletchhq/pulse/nock"
	"github.com/fletchhq/pulse/pulsesight"
	pulsequiver "github.com/fletchhq/pulse/quiver"
	"github.com/fletchhq/sight/quiversight"

	"github.com/fletchhq/billioncheckboxes/config"
)

// pulseRetention is how long Pulse keeps its rollups.
const pulseRetention = 7 * 24 * time.Hour

// telemetry is Pulse: a recorder of requests, queries, and jobs, and its
// rollups in the app database.
type telemetry struct {
	rec   *pulse.Recorder
	store *pulsenock.Store
}

func newTelemetry(ctx context.Context, db *config.DB) (*telemetry, error) {
	if err := pulsenock.Migrate(ctx, db.Database); err != nil {
		return nil, err
	}
	store, err := pulsenock.New(db.Database)
	if err != nil {
		return nil, err
	}
	rec := pulse.New(store, pulse.WithSlowThreshold(pulse.Requests, 500*time.Millisecond))
	db.AddObserver(pulsenock.QueryObserver(rec))
	return &telemetry{rec: rec, store: store}, nil
}

// wire records the app's requests, starts the recorder with the app, flushes
// it on shutdown, and schedules pruning and queue-depth samples.
func (t *telemetry) wire(app *fletch.App) {
	app.Use(pulse.HTTPMiddleware(t.rec, pulse.WithIgnorePaths(
		"/ws", "/healthz", "/readyz", "/assets/", pulsesight.StylesheetPath, quiversight.StylesheetPath)))
	ctx, stop := context.WithCancel(context.Background())
	app.OnStart(func(context.Context) error {
		t.rec.Start(ctx)
		t.rec.StartRuntimeSampler(ctx, 15*time.Second)
		if m, ok := app.Quiver().(quiver.Manager); ok {
			go pulsequiver.SampleDepth(ctx, t.rec, 30*time.Second, func(ctx context.Context) (map[string]int64, error) {
				stats, err := m.QueueStats(ctx)
				out := make(map[string]int64, len(stats))
				for _, s := range stats {
					out[s.Name] = int64(s.Counts[quiver.JobPending] + s.Counts[quiver.JobRunning])
				}
				return out, err
			})
		}
		return nil
	})
	app.OnShutdown(func(ctx context.Context) error {
		defer stop()
		return t.rec.Close(ctx)
	})
	if q := app.Quiver(); q != nil {
		quiver.Handle(q, pulsenock.PruneJob(t.store))
		_ = quiver.Schedule(q, "pulse.prune", quiver.Interval(6*time.Hour), func() pulsenock.PruneArgs {
			return pulsenock.PruneArgs{OlderThan: pulseRetention}
		})
	}
}
