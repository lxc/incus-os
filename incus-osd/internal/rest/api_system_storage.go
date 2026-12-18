package rest

import (
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strconv"
	"strings"

	ocapi "github.com/FuturFusion/operations-center/shared/api"

	"github.com/lxc/incus-os/incus-osd/api"
	"github.com/lxc/incus-os/incus-osd/internal/providers"
	"github.com/lxc/incus-os/incus-osd/internal/rest/response"
	"github.com/lxc/incus-os/incus-osd/internal/scheduling"
	"github.com/lxc/incus-os/incus-osd/internal/storage"
	"github.com/lxc/incus-os/incus-osd/internal/zfs"
)

// swagger:operation GET /1.0/system/storage system system_get_storage
//
//	Get storage information
//
//	Returns information about drives present in the system and the status of any local storage pools.
//
//	---
//	produces:
//	  - application/json
//	responses:
//	  "200":
//	    description: State and configuration for the system storage
//	    schema:
//	      type: object
//	      description: Sync response
//	      properties:
//	        type:
//	          description: Response type
//	          example: sync
//	          type: string
//	        status:
//	          type: string
//	          description: Status description
//	          example: Success
//	        status_code:
//	          type: integer
//	          description: Status code
//	          example: 200
//	        metadata:
//	          $ref: "#/definitions/SystemStorage"
//	  "500":
//	    $ref: "#/responses/InternalServerError"

// swagger:operation PUT /1.0/system/storage system system_put_storage
//
//	Update system storage configuration
//
//	Creates or updates a local storage pool.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: Storage configuration
//	    required: true
//	    schema:
//	      $ref: "#/definitions/SystemStorage"
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiSystemStorage(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	switch r.Method {
	case http.MethodGet:
		info, pools, err := storage.GetStorageInfo(r.Context())
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}

		s.state.System.Storage.Config.Pools = pools

		ret := api.SystemStorage{
			State:  info,
			Config: s.state.System.Storage.Config,
		}

		// Return the current system storage state.
		_ = response.SyncResponse(true, ret).Render(w)
	case http.MethodPut:
		// Ensure any state updates are persisted.
		defer s.state.Save()

		// Read the new config.
		storageStruct := &api.SystemStorage{}

		counter := &countWrapper{ReadCloser: r.Body}

		err := json.NewDecoder(counter).Decode(storageStruct)
		if err != nil && counter.n > 0 {
			_ = response.BadRequest(err).Render(w)

			return
		}

		// Apply the device rules.
		err = storage.ValidateDeviceRules(storageStruct.Config.DeviceRules)
		if err != nil {
			_ = response.BadRequest(err).Render(w)

			return
		}

		s.state.System.Storage.Config.DeviceRules = storageStruct.Config.DeviceRules

		err = storage.ApplyDeviceRules(storageStruct.Config.DeviceRules)
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}

		// Apply new schedule to the job scheduler.
		err = s.jobScheduler.RegisterJob(scheduling.JobName(zfs.PoolScrubJob), storageStruct.Config.ScrubSchedule, zfs.ScrubAllPools, nil)
		if err != nil {
			if errors.Is(err, scheduling.ErrInvalidSchedule) {
				_ = response.BadRequest(errors.New("invalid expression provided for scrub schedule")).Render(w)

				return
			}

			_ = response.InternalError(err).Render(w)

			return
		}

		// Update scrub schedule in state.
		s.state.System.Storage.Config.ScrubSchedule = storageStruct.Config.ScrubSchedule

		// Apply new trim schedule to the job scheduler.
		err = s.jobScheduler.RegisterJob(scheduling.JobName(zfs.PoolTrimJob), storageStruct.Config.TrimSchedule, zfs.TrimAllPools, nil)
		if err != nil {
			if errors.Is(err, scheduling.ErrInvalidSchedule) {
				_ = response.BadRequest(errors.New("invalid expression provided for trim schedule")).Render(w)

				return
			}

			_ = response.InternalError(err).Render(w)

			return
		}

		// Update trim schedule in state.
		s.state.System.Storage.Config.TrimSchedule = storageStruct.Config.TrimSchedule

		// Create or update a pool.
		if len(storageStruct.Config.Pools) == 0 {
			_ = response.EmptySyncResponse.Render(w)

			return
		}

		for _, pool := range storageStruct.Config.Pools {
			if !storage.PoolExists(r.Context(), pool.Name) {
				err = zfs.CreateZpool(r.Context(), pool, s.state)
			} else {
				err = zfs.UpdateZpool(r.Context(), pool)
			}

			if err != nil {
				_ = response.InternalError(err).Render(w)

				return
			}
		}

		// Notify the provider.
		err = providers.Notify(r.Context(), s.state, ocapi.ServerSelfUpdateCauseStorageConfigChanged)
		if err != nil {
			_ = response.InternalError(err).Render(w)

			return
		}

		_ = response.EmptySyncResponse.Render(w)
	default:
		// If none of the supported methods, return NotImplemented.
		_ = response.NotImplemented(nil).Render(w)
	}
}

// swagger:operation POST /1.0/system/storage/:delete-pool system system_post_storage_delete_pool
//
//	Delete local pool
//
//	Destroys a local storage pool.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: The pool to be deleted
//	    required: true
//	    schema:
//	      type: object
//	      example: {"name":"mypool"}
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiSystemStorageDeletePool(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	type deleteStruct struct {
		Name string `json:"name"`
	}

	config := &deleteStruct{}

	counter := &countWrapper{ReadCloser: r.Body}

	err := json.NewDecoder(counter).Decode(config)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	if config.Name == "" {
		_ = response.BadRequest(errors.New("no pool name provided")).Render(w)

		return
	}

	// Delete the pool.
	err = zfs.DestroyZpool(r.Context(), config.Name, s.state.OS.Name)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	// Notify the provider.
	err = providers.Notify(r.Context(), s.state, ocapi.ServerSelfUpdateCauseStorageConfigChanged)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/system/storage/:wipe-drive system system_post_storage_wipe_drive
//
//	Wipe a drive
//
//	Wipes all data from the specified drive. Existing data on the drive will be opportunistically wiped
//	via `blkdiscard` unless "secure_wipe" is true, which will guarantee all data is erased. On large
//	spinning drives that don't support `blkdiscard`, securely wiping the drive may take a very long time.
//	The request remains pending until the wipe has completed.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: The drive to be wiped
//	    required: true
//	    schema:
//	      $ref: "#/definitions/SystemStorageWipe"
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiSystemStorageWipeDrive(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	// Wipe the specified drive.
	wipeStruct := &api.SystemStorageWipe{}

	counter := &countWrapper{ReadCloser: r.Body}

	err := json.NewDecoder(counter).Decode(wipeStruct)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	if wipeStruct.ID == "" {
		_ = response.BadRequest(errors.New("no drive specified")).Render(w)

		return
	}

	// Send the response headers right away to avoid client timeouts during long wipes.
	// Errors are then reported through the error code in the response body.
	w.Header().Set("Connection", "keep-alive")
	w.WriteHeader(http.StatusOK)

	flusher, ok := w.(http.Flusher)
	if ok {
		flusher.Flush()
	}

	err = storage.WipeDrive(r.Context(), wipeStruct.ID, wipeStruct.SecureWipe)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	// Notify the provider.
	err = providers.Notify(r.Context(), s.state, ocapi.ServerSelfUpdateCauseStorageConfigChanged)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/system/storage/:import-pool system system_post_storage_import_pool
//
//	Import an existing storage pool
//
//	Imports an existing ZFS storage pool. For encrypted pools, this will save its encryption key,
//	making the pool automatically available on each boot. The use of unencrypted pools is strongly
//	discouraged, and each unencrypted pool must be manually imported after each boot.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: Existing pool information
//	    required: true
//	    schema:
//	      $ref: "#/definitions/SystemStoragePoolKey"
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiSystemStorageImportPool(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	// Add the specified encryption key for the manually imported pool.
	poolStruct := &api.SystemStoragePoolKey{}

	counter := &countWrapper{ReadCloser: r.Body}

	err := json.NewDecoder(counter).Decode(poolStruct)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	if poolStruct.Name == "" || poolStruct.Type == "" {
		_ = response.BadRequest(errors.New("missing pool name and type")).Render(w)

		return
	}

	if poolStruct.Type != "zfs" {
		_ = response.BadRequest(errors.New("unsupported pool type '" + poolStruct.Type + "'")).Render(w)

		return
	}

	err = zfs.ImportExistingPool(r.Context(), poolStruct.Name, poolStruct.EncryptionKey, poolStruct.Force)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	// Notify the provider.
	err = providers.Notify(r.Context(), s.state, ocapi.ServerSelfUpdateCauseStorageConfigChanged)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/system/storage/:create-volume system system_post_storage_create_volume
//
//	Create a volume
//
//	Creates a new storage pool volume.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: The volume to be created
//	    required: true
//	    schema:
//	      type: object
//	      example: {"pool":"local", "name":"my-volume", "quota":0, "use":"incus"}
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiSystemStorageCreateVolume(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	type createStruct struct {
		Pool  string `json:"pool"`
		Name  string `json:"name"`
		Quota int    `json:"quota"`
		Use   string `json:"use"`
	}

	config := &createStruct{}

	counter := &countWrapper{ReadCloser: r.Body}

	err := json.NewDecoder(counter).Decode(config)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	if config.Pool == "" {
		_ = response.BadRequest(errors.New("no pool name provided")).Render(w)

		return
	}

	if strings.Contains(config.Pool, "/") {
		_ = response.BadRequest(errors.New("invalid pool name provided")).Render(w)

		return
	}

	if config.Name == "" {
		_ = response.BadRequest(errors.New("no volume name provided")).Render(w)

		return
	}

	if strings.Contains(config.Name, "/") {
		_ = response.BadRequest(errors.New("invalid volume name provided")).Render(w)

		return
	}

	if config.Use == "" {
		_ = response.BadRequest(errors.New("no volume use provided")).Render(w)

		return
	}

	if !slices.Contains([]string{"incus", "linstor"}, config.Use) {
		_ = response.BadRequest(errors.New("invalid volume use provided")).Render(w)

		return
	}

	// Create the volume.
	props := map[string]string{}
	props["incusos:use"] = config.Use

	if config.Use == "linstor" {
		// Linstor doesn't support encryption.
		props["encryption"] = "off"
	}

	if config.Quota > 0 {
		props["quota"] = strconv.Itoa(config.Quota)
	}

	err = zfs.CreateDataset(r.Context(), config.Pool, config.Name, props)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	// Notify the provider.
	err = providers.Notify(r.Context(), s.state, ocapi.ServerSelfUpdateCauseStorageConfigChanged)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/system/storage/:delete-volume system system_post_storage_delete_volume
//
//	Delete a volume
//
//	Deletes a storage pool volume.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: The volume to be deleted
//	    required: true
//	    schema:
//	      type: object
//	      example: {"pool":"local", "name":"my-volume", "force":true}
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiSystemStorageDeleteVolume(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	type deleteStruct struct {
		Pool  string `json:"pool"`
		Name  string `json:"name"`
		Force bool   `json:"force"`
	}

	config := &deleteStruct{}

	counter := &countWrapper{ReadCloser: r.Body}

	err := json.NewDecoder(counter).Decode(config)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	if config.Pool == "" {
		_ = response.BadRequest(errors.New("no pool name provided")).Render(w)

		return
	}

	if strings.Contains(config.Pool, "/") {
		_ = response.BadRequest(errors.New("invalid pool name provided")).Render(w)

		return
	}

	if config.Name == "" {
		_ = response.BadRequest(errors.New("no volume name provided")).Render(w)

		return
	}

	if strings.Contains(config.Name, "/") {
		_ = response.BadRequest(errors.New("invalid volume name provided")).Render(w)

		return
	}

	// Delete the volume.
	err = zfs.DestroyDataset(r.Context(), config.Pool, config.Name, config.Force)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	// Notify the provider.
	err = providers.Notify(r.Context(), s.state, ocapi.ServerSelfUpdateCauseStorageConfigChanged)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/system/storage/:scrub-pool system system_post_storage_scrub_pool
//
//	Scrub local pool
//
//	Starts a scrub for a local storage pool.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: The pool to be scrubbed
//	    required: true
//	    schema:
//	      type: object
//	      example: {"name":"mypool"}
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "409":
//	    $ref: "#/responses/Conflict"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (*Server) apiSystemStorageScrubPool(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	type scrubStruct struct {
		Name string `json:"name"`
	}

	config := &scrubStruct{}

	counter := &countWrapper{ReadCloser: r.Body}

	err := json.NewDecoder(counter).Decode(config)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	if config.Name == "" {
		_ = response.BadRequest(errors.New("no pool name provided")).Render(w)

		return
	}

	// Scrub the pool.
	err = zfs.ScrubZpool(r.Context(), config.Name)
	if err != nil {
		if errors.Is(err, storage.ErrScrubAlreadyInProgress) {
			_ = response.Conflict(err).Render(w)
		} else {
			_ = response.InternalError(err).Render(w)
		}

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/system/storage/:trim-pool system system_post_storage_trim_pool
//
//	Trim local pool
//
//	Starts a trim for a local storage pool.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: The pool to be trimmed
//	    required: true
//	    schema:
//	      type: object
//	      example: {"name":"mypool"}
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "409":
//	    $ref: "#/responses/Conflict"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (*Server) apiSystemStorageTrimPool(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	type trimStruct struct {
		Name string `json:"name"`
	}

	config := &trimStruct{}

	counter := &countWrapper{ReadCloser: r.Body}

	err := json.NewDecoder(counter).Decode(config)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	if config.Name == "" {
		_ = response.BadRequest(errors.New("no pool name provided")).Render(w)

		return
	}

	// Trim the pool.
	err = zfs.TrimZpool(r.Context(), config.Name)
	if err != nil {
		switch {
		case errors.Is(err, storage.ErrTrimAlreadyInProgress):
			_ = response.Conflict(err).Render(w)
		case errors.Is(err, storage.ErrTrimNotSupported):
			_ = response.BadRequest(err).Render(w)
		default:
			_ = response.InternalError(err).Render(w)
		}

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/system/storage/:encrypt-drive system system_post_storage_encrypt_drive
//
//	Encrypt a raw drive
//
//	Wipes and encrypts a raw drive using a random LUKS key that will be used by the system to unlock on boot.
//	Existing data on the drive will be opportunistically wiped via `blkdiscard` unless "secure_wipe" is true,
//	which will guarantee all data is erased. On large spinning drives that don't support `blkdiscard`, securely
//	wiping the drive may take a very long time.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: The drive to be encrypted
//	    required: true
//	    schema:
//	      $ref: "#/definitions/SystemStorageEncrypt"
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiSystemStorageEncryptDrive(w http.ResponseWriter, r *http.Request) { //nolint:dupl
	commonDeviceEncrypt(w, r, s, "encrypt-drive")
}

// swagger:operation POST /1.0/system/storage/:add-swap-device system system_post_storage_add_swap_device
//
//	Add an encrypted swap device
//
//	Wipes and encrypts a raw drive using a random LUKS key, then formats it for use as a swap partition.
//	Existing data on the drive will be opportunistically wiped via `blkdiscard` unless "secure_wipe" is true,
//	which will guarantee all data is erased. On large spinning drives that don't support `blkdiscard`, securely
//	wiping the drive may take a very long time.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: The drive to be used as an encrypted swap device
//	    required: true
//	    schema:
//	      $ref: "#/definitions/SystemStorageEncrypt"
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiSystemStorageAddSwapDevice(w http.ResponseWriter, r *http.Request) { //nolint:dupl
	commonDeviceEncrypt(w, r, s, "add-swap")
}

// swagger:operation POST /1.0/system/storage/:remove-swap-device system system_post_storage_remove_swap_device
//
//	Remove an encrypted swap device
//
//	Deactivates and removes an existing encrypted swap device. Existing data on the drive will be
//	opportunistically wiped via `blkdiscard` unless "secure_wipe" is true, which will guarantee all data
//	is erased. On large spinning drives that don't support `blkdiscard`, securely wiping the drive may
//	take a very long time.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: The encrypted swap device to deactivate and remove
//	    required: true
//	    schema:
//	      $ref: "#/definitions/SystemStorageEncrypt"
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiSystemStorageRemoveSwapDevice(w http.ResponseWriter, r *http.Request) { //nolint:dupl
	commonDeviceEncrypt(w, r, s, "remove-swap")
}

func commonDeviceEncrypt(w http.ResponseWriter, r *http.Request, s *Server, action string) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	// Parse the request.
	encryptStruct := &api.SystemStorageEncrypt{}

	counter := &countWrapper{ReadCloser: r.Body}

	err := json.NewDecoder(counter).Decode(encryptStruct)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	if encryptStruct.ID == "" {
		_ = response.BadRequest(errors.New("no drive specified")).Render(w)

		return
	}

	switch action {
	case "encrypt-drive":
		// Encrypt the drive.
		err = storage.EncryptDrive(r.Context(), encryptStruct.ID, encryptStruct.SecureWipe)
	case "add-swap":
		// Add a new swap device.
		err = storage.AddSwapDevice(r.Context(), encryptStruct.ID, encryptStruct.SecureWipe)
	case "remove-swap":
		// Remove a swap device.
		err = storage.RemoveSwapDevice(r.Context(), encryptStruct.ID, encryptStruct.SecureWipe)
	default:
		_ = response.InternalError(errors.New("unsupported action " + action)).Render(w)

		return
	}

	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	// Notify the provider.
	err = providers.Notify(r.Context(), s.state, ocapi.ServerSelfUpdateCauseStorageConfigChanged)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/system/storage/:import-encrypted-drive system system_post_storage_import_encrypted_drive
//
//	Import an existing encrypted drive
//
//	Imports the encryption key needed for an existing encrypted drive.
//
//	---
//	consumes:
//	  - application/json
//	produces:
//	  - application/json
//	parameters:
//	  - in: body
//	    name: configuration
//	    description: The drive to be decrypted
//	    required: true
//	    schema:
//	      $ref: "#/definitions/SystemStorageImportEncryptedDrive"
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "400":
//	    $ref: "#/responses/BadRequest"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (s *Server) apiSystemStorageImportEncryptedDrive(w http.ResponseWriter, r *http.Request) { //nolint:dupl
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	// Parse the request.
	decryptStruct := &api.SystemStorageImportEncryptedDrive{}

	counter := &countWrapper{ReadCloser: r.Body}

	err := json.NewDecoder(counter).Decode(decryptStruct)
	if err != nil && counter.n > 0 {
		_ = response.BadRequest(err).Render(w)

		return
	}

	if decryptStruct.ID == "" {
		_ = response.BadRequest(errors.New("no drive specified")).Render(w)

		return
	}

	// Import the key for the drive.
	err = storage.ImportEncryptedDrive(r.Context(), decryptStruct.ID, decryptStruct.Key)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	// Notify the provider.
	err = providers.Notify(r.Context(), s.state, ocapi.ServerSelfUpdateCauseStorageConfigChanged)
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/system/storage/:cleanup-root system system_post_storage_cleanup_root
//
//	Clean up the root partition
//
//	Attempts to free up space on the root partition by clearing old logs and cached files.
//
//	---
//	produces:
//	  - application/json
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (*Server) apiSystemStorageCleanupRoot(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	// Clean up the root partition.
	err := storage.CleanupRootPartition(r.Context())
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}

// swagger:operation POST /1.0/system/storage/:rescan-scsi system system_post_storage_rescan_scsi
//
//	Rescan the SCSI buses
//
//	Asks every SCSI host to scan for new devices and refreshes the existing ones, picking up newly mapped LUNs.
//
//	---
//	produces:
//	  - application/json
//	responses:
//	  "200":
//	    $ref: "#/responses/EmptySyncResponse"
//	  "500":
//	    $ref: "#/responses/InternalServerError"
func (*Server) apiSystemStorageRescanSCSI(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")

	if r.Method != http.MethodPost {
		_ = response.NotImplemented(nil).Render(w)

		return
	}

	// Rescan the SCSI buses.
	err := storage.RescanSCSIBuses(r.Context())
	if err != nil {
		_ = response.InternalError(err).Render(w)

		return
	}

	_ = response.EmptySyncResponse.Render(w)
}
