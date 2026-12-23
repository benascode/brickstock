package app

import (
	"context"
	"log/slog"
	"net/http"
	"net/url"
	"os"
	"sync"
	"time"

	"go.opentelemetry.io/contrib/bridges/otelslog"
	"go.opentelemetry.io/contrib/instrumentation/net/http/otelhttp"
	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/exporters/otlp/otlplog/otlploghttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	sdklog "go.opentelemetry.io/otel/sdk/log"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/trace"
)

// Telemetry is off without OTEL_EXPORTER_OTLP_ENDPOINT. It must not contain
// names, notes, search texts or secrets: only ids, routes and SQL without values.

const scope = "brickstock"

// localLog is for secrets like the setup code: it never leaves this computer.
var localLog = slog.New(slog.NewTextHandler(os.Stdout, nil))

// startTelemetry sends traces, metrics and logs to the collector. The returned
// function sends the rest.
func startTelemetry(ctx context.Context, service string, store *Store) (stop func(), err error) {
	slog.SetDefault(localLog)
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" {
		return func() {}, nil
	}
	// OTEL_SERVICE_NAME and OTEL_RESOURCE_ATTRIBUTES win.
	res, err := resource.New(ctx, resource.WithAttributes(attribute.String("service.name", service)), resource.WithFromEnv(), resource.WithTelemetrySDK())
	if err != nil {
		return nil, err
	}
	spans, err := otlptracehttp.New(ctx)
	if err != nil {
		return nil, err
	}
	metrics, err := otlpmetrichttp.New(ctx)
	if err != nil {
		return nil, err
	}
	logs, err := otlploghttp.New(ctx)
	if err != nil {
		return nil, err
	}
	tracing := sdktrace.NewTracerProvider(sdktrace.WithResource(res), sdktrace.WithBatcher(spans),
		sdktrace.WithSampler(sdktrace.ParentBased(noLonelyCalls{})))
	metering := sdkmetric.NewMeterProvider(sdkmetric.WithResource(res), sdkmetric.WithReader(sdkmetric.NewPeriodicReader(metrics)))
	logging := sdklog.NewLoggerProvider(sdklog.WithResource(res), sdklog.WithProcessor(sdklog.NewBatchProcessor(logs)))
	otel.SetTracerProvider(tracing)
	otel.SetMeterProvider(metering)
	otel.SetErrorHandler(otel.ErrorHandlerFunc(func(err error) { localLog.Warn("cannot send telemetry", "error", err) }))
	slog.SetDefault(slog.New(slog.NewMultiHandler(localLog.Handler(), otelslog.NewHandler(scope, otelslog.WithLoggerProvider(logging)))))
	if err := store.measure(); err != nil {
		return nil, err
	}
	return func() {
		ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		var sending sync.WaitGroup
		for _, shutdown := range []func(context.Context) error{tracing.Shutdown, metering.Shutdown, logging.Shutdown} {
			sending.Go(func() {
				if err := shutdown(ctx); err != nil {
					localLog.Warn("cannot send the last telemetry", "error", err)
				}
			})
		}
		sending.Wait()
	}, nil
}

// noLonelyCalls leaves out calls to the database that belong to no request and
// no job, like waiting for work.
type noLonelyCalls struct{}

func (noLonelyCalls) ShouldSample(p sdktrace.SamplingParameters) sdktrace.SamplingResult {
	if p.Kind == trace.SpanKindClient {
		return sdktrace.NeverSample().ShouldSample(p)
	}
	return sdktrace.AlwaysSample().ShouldSample(p)
}

func (noLonelyCalls) Description() string { return "noLonelyCalls" }

// measure registers the metrics that are not about requests.
func (s *Store) measure() error {
	meter := otel.Meter(scope)
	age, err := meter.Float64ObservableGauge("brickstock.catalog.age", metric.WithUnit("s"), metric.WithDescription("Time since the last update of the catalog"))
	if err != nil {
		return err
	}
	sets, err := meter.Int64ObservableGauge("brickstock.sets", metric.WithUnit("{set}"), metric.WithDescription("Sets in the inventory"))
	if err != nil {
		return err
	}
	_, err = meter.RegisterCallback(func(ctx context.Context, o metric.Observer) error {
		var n int64
		if err := s.db.QueryRow(ctx, "SELECT count(*) FROM sets").Scan(&n); err != nil {
			return err
		}
		o.ObserveInt64(sets, n)
		updated, err := s.CatalogUpdatedAt(ctx)
		if err == nil && !updated.IsZero() {
			o.ObserveFloat64(age, time.Since(updated).Seconds())
		}
		return err
	}, age, sets)
	return err
}

// observe makes a span and a metric of every request except health checks.
func observe(next http.Handler) http.Handler {
	type key struct{}
	observed := otelhttp.NewHandler(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if u, ok := r.Context().Value(key{}).(*url.URL); ok {
			r.URL = u
		}
		next.ServeHTTP(w, r)
	}), "request", otelhttp.WithFilter(func(r *http.Request) bool { return r.URL.Path != "/healthz" }))
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		// The span must not see the query: it has what people search for.
		full := r.URL
		r = r.WithContext(context.WithValue(r.Context(), key{}, full))
		r.URL = &url.URL{Scheme: full.Scheme, Host: full.Host, Path: full.Path}
		observed.ServeHTTP(w, r)
	})
}

// observedTransport makes a span of every download.
func observedTransport() http.RoundTripper { return otelhttp.NewTransport(http.DefaultTransport) }

// job starts a span for work in the background.
func job(ctx context.Context, name string) (context.Context, trace.Span) {
	return otel.Tracer(scope).Start(ctx, name)
}
