//go:build harness

package harness

import (
	"context"
	"encoding/json"
	"flag"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/darkraise/darkpanel/test/harness/vm"
)

var (
	m12Flag       = flag.Bool("m12", false, "run the M12 scenarios; needs -os, and is a go test run of its own")
	m12RecordFlag = flag.String("m12-record", "", "directory TestM12DigestProbe writes its recordings to; empty uses a test temporary directory")
)

// m12ProbeDeadline stays under the 30-minute -timeout of the vm-m12 probe
// step, so the lab's cleanups run before go test kills the binary.
const m12ProbeDeadline = 25 * time.Minute

// m12DigestRecord is one store's answer to "which local field equals the
// registry's digest after a pull by tag", the rule the image update check
// compares with.
type m12DigestRecord struct {
	OS                 string   `json:"os"`
	Store              string   `json:"store"`
	Driver             string   `json:"driver"`
	ImageID            string   `json:"imageId"`
	RepoDigests        []string `json:"repoDigests"`
	DistributionDigest string   `json:"distributionDigest"`
}

// m12Stores are the image stores in the order the probe switches to them;
// the value is the containerd-snapshotter feature written to daemon.json.
var m12Stores = []bool{true, false}

const m12ProbeRef = "localhost:5000/probe:1"

// TestM12DigestProbe records, on a fresh VM of -os and for each Docker image
// store, the local image ID and RepoDigests of an image pulled by tag beside
// the digest the Engine's distribution endpoint reports for the same tag. Under
// each store it also runs TestDockerLiveRegistry.
func TestM12DigestProbe(t *testing.T) {
	if *osFlag == "" || !*m12Flag {
		t.Skip("no -os or -m12 given: the VM tests run in .github/workflows/harness.yml")
	}
	if *dockerapiTestFlag == "" {
		t.Fatal("harness: -dockerapi-test is required: the path of the dockerapi test binary the workflow builds")
	}
	ctx, cancel := context.WithTimeout(context.Background(), m12ProbeDeadline)
	t.Cleanup(cancel)
	out := *m12RecordFlag
	if out == "" {
		out = t.TempDir()
	}
	if err := os.MkdirAll(out, 0o755); err != nil { //nolint:gosec // G301: testdata directory committed to the repository
		t.Fatal(err)
	}
	lab := NewLab(t)
	o, img, _ := harnessImages(ctx, t)
	key, err := vm.NewKey()
	if err != nil {
		t.Fatal(err)
	}
	h := lab.Boot(ctx, t, []vm.Config{{
		Name: lab.VMName("digest"), Image: img, MemoryMiB: 2048, CPUs: 2,
		MgmtMAC: lab.MAC(NICMgmt, 12), InetMAC: lab.MAC(NICInet, 12), InetAddrs: lab.InetAddrs(12),
		McastPort: lab.McastPort, Key: key,
		Provision: TargetScript(o),
	}})[0]
	root := func(cmd string) string {
		t.Helper()
		s, err := h.Run(ctx, "sudo bash -c "+m3Quote(cmd))
		if err != nil {
			t.Fatalf("%s: %v\n%s", cmd, err, s)
		}
		return s
	}
	// Docker Hub fails a pull now and then on shared runners.
	pull := func(ref string) {
		t.Helper()
		if err := eventually(ctx, 3*time.Minute, func(ctx context.Context) error {
			_, err := h.Run(ctx, "sudo docker pull --quiet "+ref)
			return err
		}); err != nil {
			t.Fatalf("docker pull %s: %v", ref, err)
		}
	}
	if err := h.CopyFile(ctx, *dockerapiTestFlag, m4lRemote, 0o755); err != nil {
		t.Fatal(err)
	}

	var records []m12DigestRecord
	for _, snapshotter := range m12Stores {
		feature, _ := json.Marshal(map[string]any{"features": map[string]bool{"containerd-snapshotter": snapshotter}})
		root("printf %s " + m3Quote(string(feature)) + " > /etc/docker/daemon.json && systemctl restart docker")
		if err := eventually(ctx, time.Minute, func(ctx context.Context) error {
			_, err := h.Run(ctx, "sudo docker info --format '{{.Driver}}'")
			return err
		}); err != nil {
			t.Fatalf("docker did not come back with containerd-snapshotter %t: %v\n%s", snapshotter, err,
				root("journalctl -u docker --no-pager | tail -n 40"))
		}
		var info struct {
			Driver       string
			DriverStatus [][2]string
		}
		if err := json.Unmarshal([]byte(root("docker info --format '{{json .}}'")), &info); err != nil {
			t.Fatal(err)
		}
		store := "classic"
		for _, kv := range info.DriverStatus {
			if kv[1] == "io.containerd.snapshotter.v1" {
				store = "containerd"
			}
		}
		t.Run("registry-"+store, func(t *testing.T) { m12LiveRegistry(ctx, t, h) })

		pull("registry:2")
		pull("busybox:1.36")
		root("docker run -d --name m12-registry -p 127.0.0.1:5000:5000 registry:2")
		if err := eventually(ctx, time.Minute, func(ctx context.Context) error {
			_, err := h.Run(ctx, "curl -fsS http://127.0.0.1:5000/v2/")
			return err
		}); err != nil {
			t.Fatalf("the probe registry did not answer: %v\n%s", err, root("docker logs m12-registry 2>&1 | tail -n 40"))
		}
		root("docker tag busybox:1.36 " + m12ProbeRef + " && docker push --quiet " + m12ProbeRef)
		root("docker rmi " + m12ProbeRef + " busybox:1.36")
		root("docker pull --quiet " + m12ProbeRef)

		var inspect []struct {
			ID          string `json:"Id"`
			RepoDigests []string
		}
		if err := json.Unmarshal([]byte(root("docker image inspect "+m12ProbeRef)), &inspect); err != nil || len(inspect) != 1 {
			t.Fatalf("docker image inspect %s: %v, %d images", m12ProbeRef, err, len(inspect))
		}
		var dist struct {
			Descriptor struct {
				Digest string `json:"digest"`
			}
		}
		if err := json.Unmarshal([]byte(root("curl -fsS --unix-socket /var/run/docker.sock http://localhost/distribution/"+m12ProbeRef+"/json")), &dist); err != nil {
			t.Fatal(err)
		}
		r := m12DigestRecord{
			OS: o.ID, Store: store, Driver: info.Driver,
			ImageID: inspect[0].ID, RepoDigests: inspect[0].RepoDigests,
			DistributionDigest: dist.Descriptor.Digest,
		}
		b, err := json.MarshalIndent(r, "", "  ")
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(out, o.ID+"-"+store+".json"), append(b, '\n'), 0o644); err != nil { //nolint:gosec // G306: testdata committed to the repository
			t.Fatal(err)
		}
		t.Logf("%s", b)
		records = append(records, r)
		// The next store does not see this one's containers, so the registry
		// would keep the port.
		root("docker rm -f m12-registry")
	}

	if len(records) != 2 || records[0].Store != "containerd" || records[1].Store != "classic" {
		var stores []string
		for _, r := range records {
			stores = append(stores, r.Store)
		}
		t.Fatalf("stores %s, want containerd then classic", strings.Join(stores, ", "))
	}
	for _, r := range records {
		if r.DistributionDigest == "" {
			t.Errorf("%s: the distribution endpoint gave no digest", r.Store)
		}
	}
}

// m12LiveRegistry has the program at m4lRemote on h ask its Docker Engine about
// registries that stand in for real ones. The output shows each answer and what
// it is read as.
func m12LiveRegistry(ctx context.Context, t *testing.T, h *vm.VM) {
	t.Helper()
	const test = "TestDockerLiveRegistry"
	out, err := h.Run(ctx, "sudo env DARKPANEL_DOCKER_LIVE=1 "+m4lRemote+" -test.run '^"+test+"$' -test.v -test.timeout 9m 2>&1")
	t.Logf("%s:\n%s", test, out)
	if err != nil {
		t.Fatalf("harness: %s: %v", test, err)
	}
	if err := m4lVerdict(test, out); err != nil {
		t.Fatal(err)
	}
	// Without Compose on its path it passes on the Engine's answers alone.
	if !strings.Contains(out, "Compose = ") {
		t.Errorf("harness: %s tried no line of Compose, which the VM has", test)
	}
}

// TestM12xProbeWorkflow: the job that runs TestM12DigestProbe hands it the
// program that the build job compiles.
func TestM12xProbeWorkflow(t *testing.T) {
	b, err := os.ReadFile("../../.github/workflows/harness.yml")
	if err != nil {
		t.Fatal(err)
	}
	job, _ := m3dxExpoJob(string(b), "vm-m12")
	step, _ := m4lStep(job, "Record image digests per store")
	for _, want := range []string{"-run '^TestM12DigestProbe$'", `-dockerapi-test "$GITHUB_WORKSPACE/bin/harness/dockerapi.test"`} {
		if !strings.Contains(step, want) {
			t.Errorf("the probe's step of the job vm-m12 lacks %s:\n%s", want, step)
		}
	}
}
