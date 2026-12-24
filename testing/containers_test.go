package testing

import (
	"os"
	"os/exec"
	"slices"
	"strings"
	"testing"
	"time"
)

// deadPID returns the ID of a process that ran and ended.
func deadPID(t *testing.T) int {
	t.Helper()
	cmd := exec.Command(os.Args[0], "-test.run=^$")
	if err := cmd.Run(); err != nil {
		t.Fatal(err)
	}
	return cmd.Process.Pid
}

func TestContainerAbandoned(t *testing.T) {
	for _, tc := range []struct {
		name, owner string
		age         time.Duration
		want        bool
	}{
		{"this process", containerOwner(os.Getpid()), 90 * time.Minute, false},
		{"another process that runs", containerOwner(os.Getppid()), 90 * time.Minute, false},
		{"a dead process", containerOwner(deadPID(t)), 0, true},
		{"another host", "other-host/1", 90 * time.Minute, false},
		{"another host, long ago", "other-host/1", 3 * time.Hour, true},
		{"no process ID", "text", 0, false},
	} {
		if got := containerAbandoned(tc.owner, tc.age); got != tc.want {
			t.Errorf("%s: abandoned = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Two suites run at the same time. The cleanup of one must not remove a
// container of the other, however old it is.
func TestCleanupLeavesContainersOfOtherSuites(t *testing.T) {
	ensureChromeImage(t)
	start := func(owner string) string {
		out, err := exec.Command("docker", "run", "-d", "--rm", "--label", containerOwnerLabel+"="+owner, dockerImage).CombinedOutput()
		if err != nil {
			t.Fatalf("docker run: %v (%s)", err, out)
		}
		id := strings.TrimSpace(string(out))
		t.Cleanup(func() { _ = exec.Command("docker", "rm", "-f", id).Run() })
		return id
	}
	other, dead := start(containerOwner(os.Getppid())), start(containerOwner(deadPID(t)))

	hourLater, err := abandonedContainers(time.Now().Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	listed := func(id string) bool {
		return slices.ContainsFunc(hourLater, func(short string) bool { return strings.HasPrefix(id, short) })
	}
	if listed(other) || !listed(dead) {
		t.Errorf("abandoned: the container of a suite that runs %v, of a dead suite %v; want false, true", listed(other), listed(dead))
	}

	CleanupAllTestContainers()
	runs := func(id string) bool { return exec.Command("docker", "inspect", id).Run() == nil }
	if !runs(other) || runs(dead) {
		t.Errorf("after the cleanup: the container of a suite that runs is there %v, of a dead suite %v; want true, false", runs(other), runs(dead))
	}
}
