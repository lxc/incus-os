package metrics

import (
	"context"
	"errors"
	"log/slog"
	"net/http"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/collectors"
	"github.com/prometheus/client_golang/prometheus/promhttp"

	"github.com/lxc/incus-os/incus-osd/internal/applications"
	"github.com/lxc/incus-os/incus-osd/internal/state"
)

// prefix keeps the names apart from the Incus and node-exporter ones, which also have go_* and process_*.
const prefix = "incusos_"

var (
	descInfo = prometheus.NewDesc(
		prefix+"info",
		"Information about the running IncusOS release.",
		[]string{"name", "version"}, nil,
	)

	descUpdateNeedsReboot = prometheus.NewDesc(
		prefix+"update_needs_reboot",
		"Whether an update has been applied that requires a reboot (1) or not (0).",
		nil, nil,
	)

	descUpdateNextRelease = prometheus.NewDesc(
		prefix+"update_next_release_info",
		"Information about the IncusOS release that will be used on next boot, if it differs from the running one.",
		[]string{"version"}, nil,
	)

	descUpdateLastCheck = prometheus.NewDesc(
		prefix+"update_last_check_timestamp_seconds",
		"Time of the last update check, in seconds since the Unix epoch.",
		nil, nil,
	)

	descSecureBootEnabled = prometheus.NewDesc(
		prefix+"security_secure_boot_enabled",
		"Whether Secure Boot is enabled (1) or not (0).",
		nil, nil,
	)

	descSWTPM = prometheus.NewDesc(
		prefix+"security_swtpm_in_use",
		"Whether IncusOS uses its own software TPM because no TPM is available (1) or not (0).",
		nil, nil,
	)

	descApplicationInfo = prometheus.NewDesc(
		prefix+"application_info",
		"Information about an installed application.",
		[]string{"name", "version"}, nil,
	)
)

// application is an installed application, as exported in the metrics.
type application struct {
	name    string
	version string
}

// osCollector collects the metrics of IncusOS itself.
type osCollector struct {
	state        *state.State
	applications []application
}

// Describe implements prometheus.Collector.
func (*osCollector) Describe(ch chan<- *prometheus.Desc) {
	for _, desc := range []*prometheus.Desc{
		descInfo,
		descUpdateNeedsReboot,
		descUpdateNextRelease,
		descUpdateLastCheck,
		descSecureBootEnabled,
		descSWTPM,
		descApplicationInfo,
	} {
		ch <- desc
	}
}

// Collect implements prometheus.Collector.
func (c *osCollector) Collect(ch chan<- prometheus.Metric) {
	s := c.state

	for _, m := range []prometheus.Metric{
		prometheus.MustNewConstMetric(descInfo, prometheus.GaugeValue, 1, s.OS.Name, s.OS.RunningRelease),
		prometheus.MustNewConstMetric(descUpdateNeedsReboot, prometheus.GaugeValue, boolToFloat(s.System.Update.State.NeedsReboot)),
		prometheus.MustNewConstMetric(descSecureBootEnabled, prometheus.GaugeValue, boolToFloat(!s.SecureBootDisabled)),
		prometheus.MustNewConstMetric(descSWTPM, prometheus.GaugeValue, boolToFloat(s.UsingSWTPM)),
	} {
		ch <- m
	}

	if s.OS.NextRelease != "" && s.OS.NextRelease != s.OS.RunningRelease {
		ch <- prometheus.MustNewConstMetric(descUpdateNextRelease, prometheus.GaugeValue, 1, s.OS.NextRelease)
	}

	if !s.System.Update.State.LastCheck.IsZero() {
		ch <- prometheus.MustNewConstMetric(descUpdateLastCheck, prometheus.GaugeValue, float64(s.System.Update.State.LastCheck.Unix()))
	}

	for _, app := range c.applications {
		ch <- prometheus.MustNewConstMetric(descApplicationInfo, prometheus.GaugeValue, 1, app.name, app.version)
	}
}

// applicationsCollector holds the metrics the applications provide for one scrape.
// It is unchecked, as the metrics depend on the installed applications.
type applicationsCollector struct {
	metrics []prometheus.Metric
}

// Describe implements prometheus.Collector.
func (*applicationsCollector) Describe(_ chan<- *prometheus.Desc) {}

// Collect implements prometheus.Collector.
func (c *applicationsCollector) Collect(ch chan<- prometheus.Metric) {
	for _, m := range c.metrics {
		ch <- m
	}
}

// applicationMetrics gets the metrics of the applications that provide their own.
func applicationMetrics(ctx context.Context, apps []applications.Application) []prometheus.Metric {
	out := []prometheus.Metric{}

	for _, app := range apps {
		provider, ok := app.(applications.MetricsProvider)
		if !ok {
			continue
		}

		appMetrics, err := provider.Metrics(ctx)
		if err != nil {
			// The client went away, so skip the other applications without a warning.
			if errors.Is(ctx.Err(), context.Canceled) {
				return out
			}

			slog.WarnContext(ctx, "Failed to get metrics for application "+app.Name()+": "+err.Error())

			continue
		}

		out = append(out, appMetrics...)
	}

	return out
}

// handler serves the Go runtime, process and IncusOS metrics.
type handler struct {
	runtime *prometheus.Registry
	state   *state.State
}

// NewHandler returns an HTTP handler serving the IncusOS metrics.
func NewHandler(s *state.State) (http.Handler, error) {
	runtime := prometheus.NewRegistry()
	wrapped := prometheus.WrapRegistererWithPrefix(prefix, runtime)

	err := wrapped.Register(collectors.NewGoCollector())
	if err != nil {
		return nil, err
	}

	err = wrapped.Register(collectors.NewProcessCollector(collectors.ProcessCollectorOpts{}))
	if err != nil {
		return nil, err
	}

	return &handler{runtime: runtime, state: s}, nil
}

// ServeHTTP implements http.Handler.
func (h *handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	apps, err := applications.GetInstalled(r.Context(), h.state)
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)

		return
	}

	collector := &osCollector{state: h.state}
	for _, app := range apps {
		collector.applications = append(collector.applications, application{name: app.Name(), version: app.Version()})
	}

	// The IncusOS and application metrics already have the prefix, so they go in a registry of their own.
	osRegistry := prometheus.NewRegistry()

	for _, c := range []prometheus.Collector{collector, &applicationsCollector{metrics: applicationMetrics(r.Context(), apps)}} {
		err = osRegistry.Register(c)
		if err != nil {
			http.Error(w, err.Error(), http.StatusInternalServerError)

			return
		}
	}

	promhttp.HandlerFor(prometheus.Gatherers{h.runtime, osRegistry}, promhttp.HandlerOpts{
		ErrorHandling:     promhttp.ContinueOnError,
		EnableOpenMetrics: true,
	}).ServeHTTP(w, r)
}

// boolToFloat returns 1 for true and 0 for false.
func boolToFloat(b bool) float64 {
	if b {
		return 1
	}

	return 0
}
