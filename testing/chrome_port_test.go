package testing

import (
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"strings"
	"sync"
	"testing"
)

func TestParseDockerPort(t *testing.T) {
	tests := []struct {
		name    string
		output  string
		want    int
		wantErr bool
	}{
		{name: "both families", output: "0.0.0.0:32768\n[::]:32768\n", want: 32768},
		{name: "IPv4 preferred when it is second", output: "[::]:40001\n0.0.0.0:40002\n", want: 40002},
		{name: "IPv6 only", output: "[::]:32770\n", want: 32770},
		{name: "loopback", output: "127.0.0.1:55000", want: 55000},
		{name: "empty", output: "", wantErr: true},
		{name: "not a port", output: "Error: No public port '9222/tcp' published\n", wantErr: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			got, err := parseDockerPort(tt.output)
			if (err != nil) != tt.wantErr {
				t.Fatalf("parseDockerPort(%q) error = %v, wantErr %v", tt.output, err, tt.wantErr)
			}
			if got != tt.want {
				t.Errorf("parseDockerPort(%q) = %d, want %d", tt.output, got, tt.want)
			}
		})
	}
}

// TestStartDockerChromeOnFreePortConcurrent starts several Chrome containers
// at the same time. With a port picked by GetFreePort, two starts can get the
// same port and one fails. Docker picks the port here, so each start succeeds
// and each container has its own port.
func TestStartDockerChromeOnFreePortConcurrent(t *testing.T) {
	if testing.Short() {
		t.Skip("starts Docker containers")
	}
	if _, err := exec.Command("docker", "version").CombinedOutput(); err != nil {
		t.Skip("Docker not available")
	}
	ensureChromeImage(t)

	// ensureChromeImage ran above on the test goroutine, so the starts
	// below only log. A skip or a fatal error from another goroutine is
	// not allowed.
	const n = 6
	var mu sync.Mutex
	ports := make([]int, n)
	errs := make([]error, n)
	t.Cleanup(func() {
		mu.Lock()
		defer mu.Unlock()
		for _, port := range ports {
			if port != 0 {
				StopDockerChrome(t, port)
			}
		}
	})

	var wg sync.WaitGroup
	for i := 0; i < n; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			port, err := StartDockerChromeOnFreePort(t)
			mu.Lock()
			defer mu.Unlock()
			ports[i], errs[i] = port, err
		}(i)
	}
	wg.Wait()

	seen := map[int]bool{}
	for i := 0; i < n; i++ {
		if errs[i] != nil {
			t.Errorf("start %d: %v", i, errs[i])
			continue
		}
		if seen[ports[i]] {
			t.Errorf("start %d: port %d was given to two containers", i, ports[i])
		}
		seen[ports[i]] = true

		resp, err := http.Get(fmt.Sprintf("http://localhost:%d/json/version", ports[i]))
		if err != nil {
			t.Errorf("start %d: Chrome does not answer on port %d: %v", i, ports[i], err)
			continue
		}
		resp.Body.Close()

		// StopDockerChrome finds the container by its port, so the name
		// must carry the port.
		out, err := exec.Command("docker", "ps", "--filter", "name=^"+chromeContainerName(ports[i])+"$", "--format", "{{.Names}}").CombinedOutput()
		if err != nil || strings.TrimSpace(string(out)) != chromeContainerName(ports[i]) {
			t.Errorf("start %d: no container named %s (docker ps: %q, err: %v)", i, chromeContainerName(ports[i]), out, err)
		}
	}

	out, err := exec.Command("docker", "ps", "-a", "--filter", fmt.Sprintf("name=%spending-%d-", chromeContainerPrefix, os.Getpid()), "--format", "{{.Names}}").CombinedOutput()
	if err == nil && strings.TrimSpace(string(out)) != "" {
		t.Errorf("containers left under a temporary name: %s", out)
	}
}
