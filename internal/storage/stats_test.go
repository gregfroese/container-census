package storage

import (
	"testing"
	"time"

	"github.com/selfhosters-cc/container-census/internal/models"
)

func addStatsTestHost(t *testing.T, db *DB, name string) int64 {
	t.Helper()
	hostID, err := db.AddHost(models.Host{
		Name:         name,
		Address:      "unix:///var/run/docker.sock",
		CollectStats: true,
		Enabled:      true,
	})
	if err != nil {
		t.Fatalf("AddHost failed: %v", err)
	}
	return hostID
}

// Reproduces issue #8: when TZ is ahead of UTC (e.g. Europe/Madrid),
// GetContainerStats(..., 1) and AggregateOldStats compared UTC scanned_at
// strings against local time.Now() timestamps.
func TestGetContainerStats_NonUTCTimezone(t *testing.T) {
	origLocal := time.Local
	t.Cleanup(func() { time.Local = origLocal })

	// Use a fixed positive offset (+02:00) so the test does not depend on system tzdata
	time.Local = time.FixedZone("Europe/Madrid", 2*60*60)

	db := setupTestDB(t)
	hostID := addStatsTestHost(t, db, "madrid-host")

	nowUTC := time.Now().UTC()
	containerID := "abcdef1234567890abcdef1234567890"
	containers := []models.Container{
		{
			ID:            containerID,
			Name:          "web",
			Image:         "nginx:latest",
			ImageID:       "sha256:111",
			State:         "running",
			Status:        "Up 10 minutes",
			Created:       nowUTC.Add(-2 * time.Hour),
			HostID:        hostID,
			HostName:      "madrid-host",
			ScannedAt:     nowUTC.Add(-10 * time.Minute),
			CPUPercent:    12.5,
			MemoryUsage:   100 * 1024 * 1024,
			MemoryLimit:   1024 * 1024 * 1024,
			MemoryPercent: 9.76,
		},
		{
			ID:            containerID,
			Name:          "web",
			Image:         "nginx:latest",
			ImageID:       "sha256:111",
			State:         "running",
			Status:        "Up 15 minutes",
			Created:       nowUTC.Add(-2 * time.Hour),
			HostID:        hostID,
			HostName:      "madrid-host",
			ScannedAt:     nowUTC.Add(-2 * time.Minute),
			CPUPercent:    18.0,
			MemoryUsage:   120 * 1024 * 1024,
			MemoryLimit:   1024 * 1024 * 1024,
			MemoryPercent: 11.71,
		},
	}

	if err := db.SaveContainers(containers); err != nil {
		t.Fatalf("SaveContainers failed: %v", err)
	}

	// AggregateOldStats should NOT aggregate/delete records from the last hour
	if _, err := db.AggregateOldStats(); err != nil {
		t.Fatalf("AggregateOldStats failed: %v", err)
	}

	points, err := db.GetContainerStats(containerID, hostID, 1)
	if err != nil {
		t.Fatalf("GetContainerStats(1h) failed: %v", err)
	}
	if len(points) != 2 {
		t.Fatalf("Expected 2 granular stats points in last hour under +02:00 TZ, got %d", len(points))
	}
}

// Reproduces issue #9: hosts without cgroup memory accounting (e.g. Raspberry Pi)
// report MemoryLimit == 0 while still providing valid CPU stats.
func TestSaveContainers_ZeroMemoryLimitStats(t *testing.T) {
	db := setupTestDB(t)
	hostID := addStatsTestHost(t, db, "rpi1")

	nowUTC := time.Now().UTC()
	runningID := "1234567890abcdef1234567890abcdef"
	idleID := "00001111222233334444555566667777"
	stoppedID := "fedcba0987654321fedcba0987654321"

	containers := []models.Container{
		{
			ID:            runningID,
			Name:          "dockge",
			Image:         "louislam/dockge:latest",
			ImageID:       "sha256:222",
			State:         "running",
			Status:        "Up 1 hour",
			Created:       nowUTC.Add(-time.Hour),
			HostID:        hostID,
			HostName:      "rpi1",
			ScannedAt:     nowUTC.Add(-5 * time.Minute),
			CPUPercent:    0.05,
			MemoryUsage:   0,
			MemoryLimit:   0,
			MemoryPercent: 0,
		},
		{
			ID:             idleID,
			Name:           "openspeedtest",
			Image:          "openspeedtest/latest",
			ImageID:        "sha256:223",
			State:          "running",
			Status:         "Up 1 hour",
			Created:        nowUTC.Add(-time.Hour),
			HostID:         hostID,
			HostName:       "rpi1",
			ScannedAt:      nowUTC.Add(-5 * time.Minute),
			StatsCollected: true,
			CPUPercent:     0,
			MemoryUsage:    0,
			MemoryLimit:    0,
			MemoryPercent:  0,
		},
		{
			ID:        stoppedID,
			Name:      "stopped-app",
			Image:     "alpine:latest",
			ImageID:   "sha256:333",
			State:     "exited",
			Status:    "Exited (0)",
			Created:   nowUTC.Add(-time.Hour),
			HostID:    hostID,
			HostName:  "rpi1",
			ScannedAt: nowUTC.Add(-5 * time.Minute),
		},
	}

	if err := db.SaveContainers(containers); err != nil {
		t.Fatalf("SaveContainers failed: %v", err)
	}

	points, err := db.GetContainerStats(runningID, hostID, 1)
	if err != nil {
		t.Fatalf("GetContainerStats failed: %v", err)
	}
	if len(points) != 1 {
		t.Fatalf("Expected 1 stats point when MemoryLimit=0 and CPUPercent>0, got %d", len(points))
	}
	if points[0].CPUPercent != 0.05 {
		t.Errorf("Expected CPUPercent=0.05, got %v", points[0].CPUPercent)
	}

	// Idle running container with StatsCollected=true and 0 CPU/Memory should still be persisted
	idlePoints, err := db.GetContainerStats(idleID, hostID, 1)
	if err != nil {
		t.Fatalf("GetContainerStats(idle) failed: %v", err)
	}
	if len(idlePoints) != 1 {
		t.Fatalf("Expected 1 stats point for idle container with StatsCollected=true, got %d", len(idlePoints))
	}

	// Stopped container without collected stats should still have no stats points
	stoppedPoints, err := db.GetContainerStats(stoppedID, hostID, 1)
	if err != nil {
		t.Fatalf("GetContainerStats(stopped) failed: %v", err)
	}
	if len(stoppedPoints) != 0 {
		t.Errorf("Expected 0 stats points for stopped container, got %d", len(stoppedPoints))
	}

	// GetLatestContainers should preserve StatsCollected=true for containers with persisted stats
	latest, err := db.GetLatestContainers()
	if err != nil {
		t.Fatalf("GetLatestContainers failed: %v", err)
	}
	byID := make(map[string]models.Container, len(latest))
	for _, c := range latest {
		byID[c.ID] = c
	}
	if !byID[runningID].StatsCollected {
		t.Errorf("Expected StatsCollected=true for running container with CPU stats")
	}
	if !byID[idleID].StatsCollected {
		t.Errorf("Expected StatsCollected=true for idle container with collected stats")
	}
	if byID[stoppedID].StatsCollected {
		t.Errorf("Expected StatsCollected=false for stopped container without stats")
	}
}

// Reproduces slice bounds panic when containerID is shorter than 12 characters.
func TestGetContainerStats_ShortContainerID(t *testing.T) {
	db := setupTestDB(t)
	hostID := addStatsTestHost(t, db, "short-id-host")

	nowUTC := time.Now().UTC()
	shortID := "container-1" // 11 chars (< 12)

	err := db.SaveContainers([]models.Container{
		{
			ID:          shortID,
			Name:        "short",
			Image:       "alpine:latest",
			ImageID:     "sha256:444",
			State:       "running",
			Status:      "Up 5 minutes",
			Created:     nowUTC.Add(-time.Hour),
			HostID:      hostID,
			HostName:    "short-id-host",
			ScannedAt:   nowUTC.Add(-2 * time.Minute),
			CPUPercent:  5.0,
			MemoryUsage: 1024,
			MemoryLimit: 2048,
		},
	})
	if err != nil {
		t.Fatalf("SaveContainers failed: %v", err)
	}

	points, err := db.GetContainerStats(shortID, hostID, 1)
	if err != nil {
		t.Fatalf("GetContainerStats failed: %v", err)
	}
	if len(points) != 1 {
		t.Fatalf("Expected 1 stats point for short container ID, got %d", len(points))
	}
}
