package rutracker

import (
	"strings"
	"sync"

	"github.com/haproxytech/kubernetes-ingress/pkg/utils"
)

var (
	runtimeUpdateTrackerSingleton *RuntimeUpdateTracker
	doOnce                        sync.Once
)

type RuntimeUpdateTracker struct {
	mu sync.RWMutex
	// server contains the tracking of all runtime commands performed on a given server
	// TrackingKey is the server name (backend/server) from
	//   func (rb *RuntimeBackend) ComputeServerName(address string) string {
	server map[trackingKey]TrackingData
}

type (
	trackingKey        string
	RuntimeCommandType string
	Status             string
)

const (
	StatusUnknown = "Unknown"
	StatusSuccess = "Success"
	StatusFailure = "Failure"
	StatusPending = "Pending"
)

const (
	TypeCreation    = "Create"
	TypeDeletion    = "Delete"
	TypeUpdate      = "Update"
	TypeMaintenance = "Maintenance"
)

type TrackingData struct {
	// GlobalStatus is:
	// StatusSuccess if all DetailedStatus are StatusSuccess
	// StatusFailure if at least one DetailedStatus for 1 command failed
	GlobalStatus   Status
	CommandsStatus map[RuntimeCommandType]StatusData
}

type StatusData struct {
	Status Status
	Error  error // set if Status == StatusFailure
}

func GetRuntimeUpdateTracker() *RuntimeUpdateTracker {
	doOnce.Do(func() {
		runtimeUpdateTrackerSingleton = &RuntimeUpdateTracker{
			server: make(map[trackingKey]TrackingData),
		}
	})
	return runtimeUpdateTrackerSingleton
}

func getTrackingKeyForServer(backendName, serverName string) trackingKey {
	return trackingKey(backendName + "/" + serverName)
}

func (rut *RuntimeUpdateTracker) Reset() {
	rut.mu.Lock()
	defer rut.mu.Unlock()
	rut.server = make(map[trackingKey]TrackingData)
}

func (rut *RuntimeUpdateTracker) ensureServerRuntimeTracking(key trackingKey, ruType RuntimeCommandType) {
	if _, ok := rut.server[key]; !ok {
		rut.server[key] = TrackingData{
			CommandsStatus: make(map[RuntimeCommandType]StatusData),
			GlobalStatus:   StatusUnknown,
		}
	}
	if _, ok := rut.server[key].CommandsStatus[ruType]; !ok {
		rut.server[key].CommandsStatus[ruType] = StatusData{
			Status: StatusUnknown,
		}
	}
}

func (rut *RuntimeUpdateTracker) TrackCommandForServer(backendName, serverName string, ruType RuntimeCommandType, data StatusData) {
	rut.mu.Lock()
	defer rut.mu.Unlock()
	key := getTrackingKeyForServer(backendName, serverName)
	rut.ensureServerRuntimeTracking(key, ruType)

	switch data.Status {
	case StatusFailure:
		if data.Error != nil && strings.Contains(data.Error.Error(), "No such backend") {
			// New backend, not yet reloaded into haproxy: the reload creates the server anyway.
			utils.GetLogger().Debugf("[RUNTIME] [SERVER] [%s] - %s: backend not in running process yet", ruType, key)
		} else {
			utils.GetLogger().Debugf("[RUNTIME] [SERVER] [%s] - failure - %s. err: %v", ruType, key, data.Error)
		}
	case StatusSuccess:
		utils.GetLogger().Debugf("[RUNTIME] [SERVER] [%s] - success - %s ", ruType, key)
	}

	trackingDatas := rut.server[key]
	if ruType == TypeCreation || ruType == TypeUpdate || ruType == TypeMaintenance {
		// A new mutation invalidates evidence about an earlier removal in this cycle.
		delete(trackingDatas.CommandsStatus, TypeDeletion)
	}
	// Global Status
	switch ruType {
	case TypeCreation, TypeUpdate:
		if data.Status == StatusFailure {
			// Any failure => GlobalStatus is Failure
			trackingDatas.GlobalStatus = StatusFailure
		} else if data.Status == StatusSuccess && trackingDatas.GlobalStatus == StatusUnknown {
			// GlobalStatus still unknown and success => Success
			trackingDatas.GlobalStatus = StatusSuccess
		}
	case TypeDeletion:
		// A deletion says nothing about whether the server exists in the process.
	}

	trackingDatas.CommandsStatus[ruType] = data
	rut.server[key] = trackingDatas
}

func (rut *RuntimeUpdateTracker) GlobalStatusForServer(backendName, serverName string) Status {
	rut.mu.RLock()
	defer rut.mu.RUnlock()
	key := getTrackingKeyForServer(backendName, serverName)
	trackingDatas, ok := rut.server[key]
	if !ok {
		return StatusUnknown
	}
	status := trackingDatas.GlobalStatus
	return status
}

// CommandStatusForServer exposes same-cycle evidence; Reset discards it after
// every transaction, including failed ones.
func (rut *RuntimeUpdateTracker) CommandStatusForServer(backendName, serverName string, command RuntimeCommandType) StatusData {
	rut.mu.RLock()
	defer rut.mu.RUnlock()
	if data, ok := rut.server[getTrackingKeyForServer(backendName, serverName)].CommandsStatus[command]; ok {
		return data
	}
	return StatusData{Status: StatusUnknown}
}
