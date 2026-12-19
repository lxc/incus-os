package applications

import (
	"context"
	"crypto/tls"
	"io"

	"github.com/prometheus/client_golang/prometheus"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/rest/response"
)

// Application represents an installed application.
type Application interface { //nolint:interfacebloat
	Action(ctx context.Context, data api.ApplicationAction) error
	AddTrustedCertificate(ctx context.Context, name string, cert string) error
	AvailableVersions() []string
	CanBeReplaced(ctx context.Context, otherAppName string) error
	ConfigureLocalStorage(ctx context.Context) error
	Debug(ctx context.Context, data any) response.Response
	DebugStruct() any
	FactoryReset(ctx context.Context) error
	FriendlyVersion() string
	Get(ctx context.Context) (any, error)
	GetBackup(archive io.Writer, complete bool) error
	GetClientCertificate() (*tls.Certificate, error)
	GetDependencies() []string
	GetListenAddress(ctx context.Context) (string, error)
	GetServerCertificate() (*tls.Certificate, error)
	Initialize(ctx context.Context) error
	IsInitialized() bool
	IsInstalled() bool
	IsPinned() bool
	IsPrimary() bool
	IsRunning(ctx context.Context) bool
	Name() string
	NeedsLateUpdateCheck() bool
	ProvidesNetworking() bool
	Restart(ctx context.Context) error
	RestoreBackup(archive io.Reader) error
	SetFriendlyVersion(ctx context.Context) error
	SetVersions(version string, availableVersions []string)
	Struct() any
	Start(ctx context.Context) error
	StartupWeight() int
	Stop(ctx context.Context) error
	SwitchVersion(newVersion string) error
	Update(ctx context.Context) error
	UpdateConfig(ctx context.Context, req any) error
	WipeLocalData(ctx context.Context) error
	Version() string
}

// MetricsProvider is implemented by applications which provide their own metrics.
type MetricsProvider interface {
	Metrics(ctx context.Context) ([]prometheus.Metric, error)
}
