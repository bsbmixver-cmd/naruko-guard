package disk

import (
	"context"
	"fmt"
	"log/slog"
	"os/exec"
	"regexp"
	"strings"
	"sync"
	"time"
)

var diskIDRegexp = regexp.MustCompile(`^disk\d+$`)

type MountState struct {
	Serial      string    `json:"serial"`
	VolumeUUID  string    `json:"volume_uuid,omitempty"`
	Name        string    `json:"name"`
	Identifier  string    `json:"identifier"`
	MountPoint  string    `json:"mount_point"`
	IsMounted   bool      `json:"mounted"`
	LastMount   time.Time `json:"last_mount,omitempty"`
	LastUnmount time.Time `json:"last_unmount,omitempty"`
}

type Controller struct {
	logger          *slog.Logger
	ioTimeoutSec    int
	ioPollSec       int

	mu              sync.RWMutex
	states          map[string]*MountState // keyed by serial
}

func NewController(logger *slog.Logger, ioTimeoutSec, ioPollSec int) *Controller {
	if ioTimeoutSec == 0 {
		ioTimeoutSec = 300
	}
	if ioPollSec == 0 {
		ioPollSec = 10
	}
	return &Controller{
		logger:       logger,
		ioTimeoutSec: ioTimeoutSec,
		ioPollSec:    ioPollSec,
		states:       make(map[string]*MountState),
	}
}

func (c *Controller) RegisterDisk(id, name, volumeUUID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.states[id] = &MountState{
		Serial:     id,
		VolumeUUID: volumeUUID,
		Name:       name,
	}
}

func (c *Controller) GetState(serial string) *MountState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	if s, ok := c.states[serial]; ok {
		cp := *s
		return &cp
	}
	return nil
}

func (c *Controller) GetAllStates() []MountState {
	c.mu.RLock()
	defer c.mu.RUnlock()
	result := make([]MountState, 0, len(c.states))
	for _, s := range c.states {
		result = append(result, *s)
	}
	return result
}

func (c *Controller) IsAnyMounted() bool {
	c.mu.RLock()
	defer c.mu.RUnlock()
	for _, s := range c.states {
		if s.IsMounted {
			return true
		}
	}
	return false
}

func (c *Controller) Mount(serial string) error {
	identifier, err := c.findDiskIdentifier(serial)
	if err != nil {
		return fmt.Errorf("disk not found: %w", err)
	}

	c.logger.Info("mounting disk", "serial", serial, "identifier", identifier)

	out, err := exec.Command("diskutil", "mountDisk", identifier).CombinedOutput()
	if err != nil {
		return fmt.Errorf("diskutil mountDisk failed: %s: %w", strings.TrimSpace(string(out)), err)
	}

	// Discover mount point outside lock
	mp := c.discoverMountPoint(identifier)

	c.mu.Lock()
	if s, ok := c.states[serial]; ok {
		s.IsMounted = true
		s.Identifier = identifier
		s.LastMount = time.Now()
		s.MountPoint = mp
	}
	c.mu.Unlock()

	c.logger.Info("disk mounted", "serial", serial, "identifier", identifier)
	return nil
}

func (c *Controller) Unmount(ctx context.Context, serial string) error {
	c.mu.RLock()
	state, ok := c.states[serial]
	c.mu.RUnlock()

	if !ok {
		return fmt.Errorf("unknown disk: %s", serial)
	}

	identifier := state.Identifier
	mountPoint := state.MountPoint
	if identifier == "" {
		var err error
		identifier, err = c.findDiskIdentifier(serial)
		if err != nil {
			return fmt.Errorf("disk not found: %w", err)
		}
		mountPoint = c.discoverMountPoint(identifier)
		if mountPoint == "" && state.VolumeUUID != "" {
			mountPoint = c.discoverMountPointByUUID(state.VolumeUUID)
		}
	}

	// FIX穴2: I/O safety guard using mount point (not device file)
	if mountPoint != "" {
		if err := c.waitForIO(ctx, mountPoint); err != nil {
			return fmt.Errorf("I/O guard: %w", err)
		}
	}

	c.logger.Info("unmounting disk", "serial", serial, "identifier", identifier)

	// Retry up to 3 times
	var lastErr error
	for attempt := 0; attempt < 3; attempt++ {
		out, err := exec.Command("diskutil", "unmountDisk", identifier).CombinedOutput()
		if err == nil {
			c.mu.Lock()
			if s, ok := c.states[serial]; ok {
				s.IsMounted = false
				s.LastUnmount = time.Now()
				s.MountPoint = ""
			}
			c.mu.Unlock()

			c.logger.Info("disk unmounted", "serial", serial, "identifier", identifier)
			return nil
		}
		lastErr = fmt.Errorf("diskutil unmountDisk failed (attempt %d): %s: %w", attempt+1, strings.TrimSpace(string(out)), err)
		c.logger.Warn("unmount retry", "attempt", attempt+1, "error", lastErr)

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(5 * time.Second):
		}
	}

	return lastErr
}

func (c *Controller) EmergencyUnmountAll(ctx context.Context) []error {
	c.mu.RLock()
	mounted := make([]string, 0)
	for serial, s := range c.states {
		if s.IsMounted {
			mounted = append(mounted, serial)
		}
	}
	c.mu.RUnlock()

	var errs []error
	for _, serial := range mounted {
		if err := c.Unmount(ctx, serial); err != nil {
			errs = append(errs, fmt.Errorf("%s: %w", serial, err))
		}
	}
	return errs
}

// FIX穴2: waitForIO uses fuser -m <mountpoint> to detect volume-level I/O
func (c *Controller) waitForIO(ctx context.Context, mountPoint string) error {
	timeout := time.Duration(c.ioTimeoutSec) * time.Second
	pollInterval := time.Duration(c.ioPollSec) * time.Second
	deadline := time.Now().Add(timeout)

	for {
		busy, err := c.checkMountBusy(mountPoint)
		if err != nil {
			c.logger.Warn("fuser check failed", "error", err)
			return nil
		}
		if !busy {
			return nil
		}

		if time.Now().After(deadline) {
			return fmt.Errorf("I/O timeout: %s still busy after %s", mountPoint, timeout)
		}

		c.logger.Info("waiting for I/O to complete", "mountpoint", mountPoint)

		select {
		case <-ctx.Done():
			return ctx.Err()
		case <-time.After(pollInterval):
		}
	}
}

// FIX穴2: checkMountBusy uses lsof +D to check mount point level I/O
// This is heavier than +f but actually detects files open on the volume
func (c *Controller) checkMountBusy(mountPoint string) (bool, error) {
	// Use lsof +D with a short timeout to check for open files on mount point
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "lsof", "+D", mountPoint)
	out, err := cmd.CombinedOutput()
	if err != nil {
		if exitErr, ok := err.(*exec.ExitError); ok && exitErr.ExitCode() == 1 {
			return false, nil
		}
		if ctx.Err() != nil {
			// lsof timed out — assume busy to be safe
			return true, nil
		}
		return false, fmt.Errorf("lsof failed: %w", err)
	}
	lines := strings.Split(strings.TrimSpace(string(out)), "\n")
	return len(lines) > 1, nil
}

func (c *Controller) findDiskIdentifier(id string) (string, error) {
	c.mu.RLock()
	state := c.states[id]
	c.mu.RUnlock()

	// If this disk uses Volume UUID, search partitions
	if state != nil && state.VolumeUUID != "" {
		return c.findDiskByVolumeUUID(state.VolumeUUID)
	}

	// Original serial-based search on whole disks
	out, err := exec.Command("diskutil", "list", "-plist", "external").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("diskutil list failed: %w", err)
	}

	disks := extractDiskIdentifiers(string(out))
	for _, diskID := range disks {
		info, err := getDiskInfo(diskID)
		if err != nil {
			continue
		}
		if matchesSerial(info, id) {
			return diskID, nil
		}
	}

	return "", fmt.Errorf("no disk found with serial: %s", id)
}

// findDiskByVolumeUUID searches all external disk partitions for a matching Volume UUID,
// then resolves back to the physical whole disk identifier for mount/unmount operations.
func (c *Controller) findDiskByVolumeUUID(volumeUUID string) (string, error) {
	out, err := exec.Command("diskutil", "list", "-plist", "external").CombinedOutput()
	if err != nil {
		return "", fmt.Errorf("diskutil list failed: %w", err)
	}

	// Get all disk identifiers (whole disks)
	wholeDiskIDs := extractDiskIdentifiers(string(out))

	// For each whole disk, list its partitions and check Volume UUID
	for _, wholeDisk := range wholeDiskIDs {
		partOut, err := exec.Command("diskutil", "list", "-plist", wholeDisk).CombinedOutput()
		if err != nil {
			continue
		}
		partitions := extractAllIdentifiers(string(partOut))
		for _, part := range partitions {
			if part == wholeDisk {
				continue // skip the whole disk itself
			}
			info, err := getDiskInfo(part)
			if err != nil {
				continue
			}
			if matchesVolumeUUID(info, volumeUUID) {
				// Found the partition — resolve to physical whole disk
				physDisk := resolvePhysicalDisk(info, wholeDisk)
				c.logger.Info("volume UUID matched",
					"uuid", volumeUUID, "partition", part, "physical_disk", physDisk)
				return physDisk, nil
			}
		}
	}

	return "", fmt.Errorf("no disk found with volume UUID: %s", volumeUUID)
}

// resolvePhysicalDisk traces an APFS volume/container back to its physical disk.
// If "APFS Physical Store" is present (e.g. disk4s2), traces to its parent whole disk (disk4).
// For non-APFS disks (e.g. exFAT), returns wholeDisk as-is.
func resolvePhysicalDisk(partitionInfo, wholeDisk string) string {
	physicalStore := ""
	for _, line := range strings.Split(partitionInfo, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "APFS Physical Store:") {
			physicalStore = strings.TrimSpace(strings.TrimPrefix(line, "APFS Physical Store:"))
			break
		}
	}

	if physicalStore == "" {
		return wholeDisk
	}

	// physicalStore is like "disk4s2" — get its info to find the parent whole disk
	parentInfo, err := getDiskInfo(physicalStore)
	if err != nil {
		return wholeDisk // fallback
	}
	for _, line := range strings.Split(parentInfo, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Part of Whole:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "Part of Whole:"))
		}
	}

	return wholeDisk
}

// matchesVolumeUUID checks if diskutil info output contains the given Volume UUID.
func matchesVolumeUUID(diskInfo, volumeUUID string) bool {
	for _, line := range strings.Split(diskInfo, "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Volume UUID:") {
			value := strings.TrimSpace(strings.TrimPrefix(line, "Volume UUID:"))
			if value == volumeUUID {
				return true
			}
		}
	}
	return false
}

// extractAllIdentifiers extracts all disk identifiers (including partitions) from plist output.
func extractAllIdentifiers(plistOutput string) []string {
	seen := make(map[string]bool)
	var ids []string
	for _, line := range strings.Split(plistOutput, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "<string>") {
			start := strings.Index(line, "<string>") + len("<string>")
			end := strings.Index(line, "</string>")
			if start > 0 && end > start {
				id := line[start:end]
				if strings.HasPrefix(id, "disk") && !seen[id] {
					seen[id] = true
					ids = append(ids, id)
				}
			}
		}
	}
	return ids
}

func (c *Controller) discoverMountPoint(identifier string) string {
	out, err := exec.Command("diskutil", "info", identifier).CombinedOutput()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Mount Point:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "Mount Point:"))
		}
	}
	return ""
}

// FIX穴10: RefreshStates collects data outside lock, then updates under lock
func (c *Controller) RefreshStates() {
	c.mu.RLock()
	diskIDs := make([]string, 0, len(c.states))
	for id := range c.states {
		diskIDs = append(diskIDs, id)
	}
	c.mu.RUnlock()

	// Collect disk info outside lock
	type diskResult struct {
		diskID     string
		identifier string
		mountPoint string
		found      bool
	}
	results := make([]diskResult, len(diskIDs))
	for i, id := range diskIDs {
		identifier, err := c.findDiskIdentifier(id)
		if err != nil {
			results[i] = diskResult{diskID: id, found: false}
			continue
		}
		mp := c.discoverMountPoint(identifier)
		// For Volume UUID disks, mount point may be on a partition, not the whole disk
		if mp == "" {
			c.mu.RLock()
			state := c.states[id]
			c.mu.RUnlock()
			if state != nil && state.VolumeUUID != "" {
				mp = c.discoverMountPointByUUID(state.VolumeUUID)
			}
		}
		results[i] = diskResult{diskID: id, identifier: identifier, mountPoint: mp, found: true}
	}

	// Update states under lock
	c.mu.Lock()
	defer c.mu.Unlock()
	for _, r := range results {
		state, ok := c.states[r.diskID]
		if !ok {
			continue
		}
		if !r.found {
			state.IsMounted = false
			state.Identifier = ""
			state.MountPoint = ""
		} else {
			state.Identifier = r.identifier
			state.IsMounted = r.mountPoint != ""
			state.MountPoint = r.mountPoint
		}
	}
}

// discoverMountPointByUUID finds the mount point for a volume with the given UUID.
func (c *Controller) discoverMountPointByUUID(volumeUUID string) string {
	out, err := exec.Command("diskutil", "info", volumeUUID).CombinedOutput()
	if err != nil {
		return ""
	}
	for _, line := range strings.Split(string(out), "\n") {
		line = strings.TrimSpace(line)
		if strings.HasPrefix(line, "Mount Point:") {
			return strings.TrimSpace(strings.TrimPrefix(line, "Mount Point:"))
		}
	}
	return ""
}

// FIX穴9: Use regexp for disk ID extraction
func extractDiskIdentifiers(plistOutput string) []string {
	seen := make(map[string]bool)
	var disks []string
	for _, line := range strings.Split(plistOutput, "\n") {
		line = strings.TrimSpace(line)
		if strings.Contains(line, "<string>") {
			start := strings.Index(line, "<string>") + len("<string>")
			end := strings.Index(line, "</string>")
			if start > 0 && end > start {
				id := line[start:end]
				if diskIDRegexp.MatchString(id) && !seen[id] {
					seen[id] = true
					disks = append(disks, id)
				}
			}
		}
	}
	return disks
}

func getDiskInfo(identifier string) (string, error) {
	out, err := exec.Command("diskutil", "info", identifier).CombinedOutput()
	if err != nil {
		return "", err
	}
	return string(out), nil
}

// FIX穴4: Strict serial matching — exact match on specific fields only
func matchesSerial(diskInfo, serial string) bool {
	for _, line := range strings.Split(diskInfo, "\n") {
		line = strings.TrimSpace(line)
		for _, prefix := range []string{
			"Disk / Partition UUID:",
			"Volume UUID:",
			"Device / Media Name:",
			"Media Name:",
		} {
			if strings.HasPrefix(line, prefix) {
				value := strings.TrimSpace(strings.TrimPrefix(line, prefix))
				if value == serial {
					return true
				}
			}
		}
	}
	return false
}
