package applications

import (
	"context"
	"crypto/tls"
	"errors"
	"fmt"
	"io"
	"slices"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/rest/response"
	"github.com/lxc/incus-os/incus-osd/internal/state"
)

type common struct {
	state *state.State

	appConfig *api.ApplicationConfig
	appState  *api.ApplicationState
}

// Action runs an application-specific action/task.
func (*common) Action(_ context.Context, _ api.ApplicationAction) error {
	return errors.New("not supported")
}

// AddTrustedCertificate adds a new trusted certificate to the application.
func (*common) AddTrustedCertificate(_ context.Context, _ string, _ string) error {
	return errors.New("not supported")
}

// AvailableVersions returns a list of available versions.
func (a *common) AvailableVersions() []string {
	return a.appState.AvailableVersions
}

// CanBeReplaced checks if it is possible to replace the installed application with an equivalent one.
func (*common) CanBeReplaced(_ context.Context, _ string) error {
	return errors.New("not supported")
}

// ConfigureLocalStorage configures local storage for the application.
func (*common) ConfigureLocalStorage(_ context.Context) error {
	return nil
}

// Debug runs a debug action.
func (*common) Debug(_ context.Context, _ any) response.Response {
	return response.NotImplemented(nil)
}

// DebugStruct returns the struct to fill with debug request data.
func (*common) DebugStruct() any {
	var data any

	return &data
}

// FactoryReset performs a full factory reset of the application.
func (*common) FactoryReset(_ context.Context) error {
	return errors.New("not supported")
}

// FriendlyVersion returns the friendly version of the application.
func (a *common) FriendlyVersion() string {
	return a.appState.FriendlyVersion
}

// GetBackup returns a tar archive backup of the application's configuration and/or state.
func (*common) GetBackup(_ io.Writer, _ bool) error {
	return errors.New("not supported")
}

// GetClientCertificate gets the client certificate for the application.
// That is, the client certificate that the application would use when
// it needs to authenticate itself with a 3rd party service (like a provider).
func (*common) GetClientCertificate() (*tls.Certificate, error) {
	return nil, errors.New("not supported")
}

// GetDependencies returns a list of other applications this application depends on.
func (*common) GetDependencies() []string {
	return nil
}

// GetListenAddress gets the address on which the application's API is listening.
func (*common) GetListenAddress(_ context.Context) (string, error) {
	return "", errors.New("not supported")
}

// GetServerCertificate gets the server certificate for the application.
// That is, the certificate which will be used when a user connects to
// the public port for the application.
func (*common) GetServerCertificate() (*tls.Certificate, error) {
	return nil, errors.New("not supported")
}

// Initialize runs first time initialization.
func (a *common) Initialize(_ context.Context) error {
	a.appState.Initialized = true

	return nil
}

// IsInitialized reports whether the application has been initialized.
func (a *common) IsInitialized() bool {
	return a.appState.Initialized
}

// IsPinned reports if the application version(s) have been pinned.
func (a *common) IsPinned() bool {
	return a.appConfig.PinCurrentVersions
}

// IsPrimary reports if the application is a primary application.
func (*common) IsPrimary() bool {
	return false
}

// IsRunning reports if the application is currently running.
func (*common) IsRunning(_ context.Context) bool {
	return false
}

// NeedsLateUpdateCheck reports if the application depends on a delayed provider update check.
func (*common) NeedsLateUpdateCheck() bool {
	return false
}

// Restart restarts runs restart action.
func (*common) Restart(_ context.Context) error {
	return nil
}

// RestoreBackup restores a tar archive backup of the application's configuration and/or state.
func (*common) RestoreBackup(_ io.Reader) error {
	return errors.New("not supported")
}

// Start runs startup action.
func (*common) Start(_ context.Context) error {
	return nil
}

// ProvidesNetworking reports if the application provides network connectivity, such as a
// routing daemon, and so must be started before the system waits for network services.
func (*common) ProvidesNetworking() bool {
	return false
}

// StartupWeight defines a non-primary application's startup weight.
// Negative values will cause the application to start before the primary,
// while positive values will be started after. An application with a
// smaller weight is started before applications with larger weights.
func (*common) StartupWeight() int {
	return -1
}

// SetVersions sets the actual and available versions for the application.
func (a *common) SetVersions(version string, availableVersions []string) {
	a.appState.Version = version
	a.appState.AvailableVersions = availableVersions
}

// Stop runs shutdown action.
func (*common) Stop(_ context.Context) error {
	return nil
}

// Struct returns a struct that holds the application's config and state.
func (*common) Struct() any {
	return &api.Application{}
}

// SwitchVersion attempts to change the configured version of the application. If no version is specified,
// try to rollback to the prior available version of the application, if available.
//
// Note that the underlying sysext images must be refreshed to actually update the running version of the application.
func (a *common) SwitchVersion(newVersion string) error {
	// Check if it's possible to change the application version.
	if len(a.appState.AvailableVersions) == 1 {
		return errors.New("only one version of the application is available locally, cannot switch to a different version")
	}

	// Determine the new application version.
	var version string

	if newVersion == "" {
		versionIndex := slices.Index(a.appState.AvailableVersions, a.appState.Version)
		if versionIndex == 0 {
			return errors.New("cannot rollback application as no earlier version is available locally")
		}

		version = a.appState.AvailableVersions[versionIndex-1]
	} else {
		if !slices.Contains(a.appState.AvailableVersions, newVersion) {
			return errors.New("cannot switch application to version '" + newVersion + "' because it does not exist locally")
		}

		version = newVersion
	}

	// Update application's version.
	a.appState.Version = version

	return nil
}

// Update triggers a partial application restart after an update.
func (*common) Update(_ context.Context) error {
	return nil
}

// UpdateConfig updates an application's configuration.
func (a *common) UpdateConfig(_ context.Context, req any) error {
	newState, ok := req.(*api.Application)
	if !ok {
		return fmt.Errorf("request type \"%T\" isn't expected Application", req)
	}

	// Update the configuration.
	*a.appConfig = newState.Config

	// Save the state.
	return a.state.Save()
}

// WipeLocalData removes local data created by the application.
func (*common) WipeLocalData(_ context.Context) error {
	return nil
}

// Version returns the installed version.
func (a *common) Version() string {
	return a.appState.Version
}
