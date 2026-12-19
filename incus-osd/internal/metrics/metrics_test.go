package metrics

import (
	"context"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/prometheus/client_golang/prometheus"
	"github.com/prometheus/client_golang/prometheus/testutil"
	"github.com/stretchr/testify/require"

	"github.com/lxc/incus-os/incus-osd/internal/applications"
	"github.com/lxc/incus-os/incus-osd/internal/state"
)

func TestOSCollector(t *testing.T) {
	t.Parallel()

	s := &state.State{}
	s.OS.Name = "IncusOS"
	s.OS.RunningRelease = "202611240000"
	s.OS.NextRelease = "202611250000"
	s.System.Update.State.NeedsReboot = true
	s.System.Update.State.LastCheck = time.Unix(1795000000, 0)
	s.UsingSWTPM = true

	apps := []application{{name: "incus", version: "202611240000"}}

	expected := `
# HELP incusos_application_info Information about an installed application.
# TYPE incusos_application_info gauge
incusos_application_info{name="incus",version="202611240000"} 1
# HELP incusos_info Information about the running IncusOS release.
# TYPE incusos_info gauge
incusos_info{name="IncusOS",version="202611240000"} 1
# HELP incusos_security_secure_boot_enabled Whether Secure Boot is enabled (1) or not (0).
# TYPE incusos_security_secure_boot_enabled gauge
incusos_security_secure_boot_enabled 1
# HELP incusos_security_swtpm_in_use Whether IncusOS uses its own software TPM because no TPM is available (1) or not (0).
# TYPE incusos_security_swtpm_in_use gauge
incusos_security_swtpm_in_use 1
# HELP incusos_update_last_check_timestamp_seconds Time of the last update check, in seconds since the Unix epoch.
# TYPE incusos_update_last_check_timestamp_seconds gauge
incusos_update_last_check_timestamp_seconds 1.795e+09
# HELP incusos_update_needs_reboot Whether an update has been applied that requires a reboot (1) or not (0).
# TYPE incusos_update_needs_reboot gauge
incusos_update_needs_reboot 1
# HELP incusos_update_next_release_info Information about the IncusOS release that will be used on next boot, if it differs from the running one.
# TYPE incusos_update_next_release_info gauge
incusos_update_next_release_info{version="202611250000"} 1
`

	err := testutil.CollectAndCompare(&osCollector{state: s, applications: apps}, strings.NewReader(expected))
	require.NoError(t, err)

	// Once running, the next release is no longer exported.
	s.OS.RunningRelease = s.OS.NextRelease

	count := testutil.CollectAndCount(&osCollector{state: s}, prefix+"update_next_release_info")
	require.Equal(t, 0, count)
}

// fakeApp is an application that provides its own metrics, or fails to.
type fakeApp struct {
	applications.Application

	metrics []prometheus.Metric
	err     error
}

func (*fakeApp) Name() string { return "fake" }

func (a *fakeApp) Metrics(_ context.Context) ([]prometheus.Metric, error) {
	return a.metrics, a.err
}

// plainApp is an application without metrics of its own.
type plainApp struct {
	applications.Application
}

func TestApplicationMetrics(t *testing.T) {
	t.Parallel()

	desc := prometheus.NewDesc(prefix+"fake_up", "Fake.", nil, nil)
	m := prometheus.MustNewConstMetric(desc, prometheus.GaugeValue, 1)

	apps := []applications.Application{
		&plainApp{},
		&fakeApp{err: errors.New("boom")},
		&fakeApp{metrics: []prometheus.Metric{m}},
	}

	// A failing application doesn't hold back the others.
	got := applicationMetrics(t.Context(), apps)
	require.Equal(t, []prometheus.Metric{m}, got)
}
