package testing

import (
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"syscall"
	"time"
)

const (
	containerOwnerLabel = "lvt.test.owner"
	// abandonedContainerAge is when a container goes although its owner cannot
	// be examined: it runs on another host, or its process ID was used again.
	abandonedContainerAge = 2 * time.Hour
)

// ContainerOwnerLabel returns the label, as key=value, that names this test
// process as the owner of a container. Give it to `docker run --label`. The
// Cleanup functions then leave the container alone while this process runs,
// so test suites can run at the same time on one machine.
func ContainerOwnerLabel() string {
	return fmt.Sprintf("%s=%s", containerOwnerLabel, containerOwner(os.Getpid()))
}

func containerOwner(pid int) string {
	host, _ := os.Hostname()
	return fmt.Sprintf("%s/%d", host, pid)
}

// CleanupChromeContainers removes the containers that a dead test process left.
// It removes no container of a process that runs, this one included.
func CleanupChromeContainers() {
	cleanupAbandonedContainers()
}

// CleanupTestContainers removes the containers that a dead test process left.
// It is the same as CleanupChromeContainers: both read the label of the owner.
func CleanupTestContainers() {
	cleanupAbandonedContainers()
}

// CleanupAllTestContainers removes the containers that a dead test process
// left. Call it before the tests start.
func CleanupAllTestContainers() {
	cleanupAbandonedContainers()
}

func cleanupAbandonedContainers() {
	ids, err := abandonedContainers(time.Now())
	if err != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to list test containers: %v\n", err)
		return
	}
	if len(ids) == 0 {
		return
	}
	if err := removeContainers(ids); err != nil {
		fmt.Fprintf(os.Stderr, "warning: failed to clean test containers: %v\n", err)
		return
	}
	fmt.Fprintf(os.Stderr, "Cleaned up %d abandoned test container(s): %s\n", len(ids), strings.Join(ids, ", "))
}

func abandonedContainers(now time.Time) ([]string, error) {
	out, err := exec.Command("docker", "ps", "-a", "--filter", "label="+containerOwnerLabel,
		"--format", `{{.ID}}|{{.Label "`+containerOwnerLabel+`"}}|{{.CreatedAt}}`).Output()
	if err != nil {
		return nil, err
	}
	var ids []string
	for _, line := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		fields := strings.Split(line, "|")
		if len(fields) != 3 {
			continue
		}
		created, err := time.Parse("2006-01-02 15:04:05 -0700 MST", fields[2])
		if err != nil {
			created = now
		}
		if containerAbandoned(fields[1], now.Sub(created)) {
			ids = append(ids, fields[0])
		}
	}
	return ids, nil
}

func containerAbandoned(owner string, age time.Duration) bool {
	if age > abandonedContainerAge {
		return true
	}
	i := strings.LastIndex(owner, "/")
	pid, err := strconv.Atoi(owner[i+1:])
	if err != nil || owner != containerOwner(pid) {
		return false
	}
	return !processRuns(pid)
}

// processRuns returns true unless the system says that the process is gone.
// Windows cannot examine a process this way, so there each process counts as
// running.
func processRuns(pid int) bool {
	p, err := os.FindProcess(pid)
	if err != nil {
		return false
	}
	err = p.Signal(syscall.Signal(0))
	return !errors.Is(err, os.ErrProcessDone) && !errors.Is(err, syscall.ESRCH)
}

func removeContainersNamed(name string) ([]string, error) {
	out, err := exec.Command("docker", "ps", "-aq", "--filter", "name=^/?"+name+"$").Output()
	if err != nil {
		return nil, err
	}
	ids := strings.Fields(string(out))
	if len(ids) == 0 {
		return nil, nil
	}
	return ids, removeContainers(ids)
}

func removeContainers(ids []string) error {
	out, err := exec.Command("docker", append([]string{"rm", "-f"}, ids...)...).CombinedOutput()
	if err != nil && !strings.Contains(string(out), "No such container") {
		return fmt.Errorf("docker rm failed: %w (%s)", err, strings.TrimSpace(string(out)))
	}
	return nil
}
