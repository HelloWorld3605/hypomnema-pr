package machines_test

import (
	"context"
	"errors"
	"log/slog"
	"os/exec"
	"regexp"
	"strings"
	"testing"
	"time"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"

	"github.com/kl3inIT/hypomnema/internal/controlplane/machines"
	"github.com/kl3inIT/hypomnema/internal/controlplane/orchestration"
	"github.com/kl3inIT/hypomnema/internal/shared/platform"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite"
	"github.com/kl3inIT/hypomnema/internal/shared/sqlite/sqlitetest"
)

const publicURL = "https://hypomnema.example"

type clock struct{ now time.Time }

func (c *clock) Now() time.Time { return c.now }

// cloud is a provider's account in memory: the machines it has, by node.
type cloud struct {
	machines  map[string]machines.Resource
	specs     []machines.Spec
	validate  error
	createErr error
	deleteErr error
	deletes   int
	// off holds the nodes whose machine is stopped.
	off      map[string]bool
	stopErr  error
	startErr error
	stops    int
	// whileStopping runs once inside a Stop, while the provider is being asked.
	whileStopping func()
}

func (c *cloud) Validate(context.Context, string, string, string) error { return c.validate }

func (c *cloud) Create(_ context.Context, s machines.Spec) (string, error) {
	c.specs = append(c.specs, s)
	if c.createErr != nil {
		return "", c.createErr
	}

	r := machines.Resource{ID: "i-" + s.NodeID, NodeID: s.NodeID, Region: s.Region, Size: s.Size, State: "running"}
	c.machines[s.NodeID] = r

	return r.ID, nil
}

func (c *cloud) Find(_ context.Context, _, nodeID string) (machines.Resource, bool, error) {
	r, ok := c.machines[nodeID]

	return r, ok, nil
}

func (c *cloud) Delete(_ context.Context, _, nodeID string) error {
	c.deletes++
	if c.deleteErr != nil {
		return c.deleteErr
	}

	delete(c.machines, nodeID)

	return nil
}

func (c *cloud) Stop(_ context.Context, _, nodeID string) error {
	c.stops++
	if c.stopErr != nil {
		return c.stopErr
	}

	if during := c.whileStopping; during != nil {
		c.whileStopping = nil
		during()
	}

	c.off[nodeID] = true

	return nil
}

func (c *cloud) Start(_ context.Context, _, nodeID string) error {
	if c.startErr != nil {
		return c.startErr
	}

	delete(c.off, nodeID)

	return nil
}

func (c *cloud) List(context.Context, string) ([]machines.Resource, error) {
	out := make([]machines.Resource, 0, len(c.machines))
	for _, r := range c.machines {
		out = append(out, r)
	}

	return out, nil
}

type world struct {
	t        *testing.T
	svc      *orchestration.Service
	clock    *clock
	cloud    *cloud
	mgr      *machines.Manager
	provider orchestration.MachineProvider
}

func newWorld(t *testing.T, url string) *world {
	t.Helper()

	db, err := sqlitetest.Open(t.Context(), sqlite.Config{Path: sqlitetest.Migrated(t, orchestration.Migrate)})
	require.NoError(t, err)
	t.Cleanup(func() { _ = db.Close() })

	w := &world{
		t:     t,
		clock: &clock{now: time.Date(2026, 11, 10, 9, 0, 0, 0, time.UTC)},
		cloud: &cloud{machines: map[string]machines.Resource{}, off: map[string]bool{}},
	}
	w.svc = orchestration.New(db, w.clock, platform.NewID)

	w.provider, err = w.svc.AddMachineProvider(t.Context(), orchestration.NewMachineProvider{
		Name: "aws", Kind: orchestration.MachineProviderAWS, KeyRef: "vault:aws", Region: "ap-southeast-1",
		Size: "t3.medium", MaxMachines: 2,
	})
	require.NoError(t, err)

	connect := func(context.Context, orchestration.MachineProvider) (machines.Provider, error) { return w.cloud, nil }
	w.mgr = machines.New(w.svc, connect, url, w.clock, slog.New(slog.DiscardHandler))

	return w
}

func (w *world) create(name string) orchestration.Node {
	w.t.Helper()

	n, err := w.mgr.Create(w.t.Context(), machines.NewMachine{Name: name, Provider: "aws"})
	require.NoError(w.t, err)

	return n
}

func (w *world) node(id string) orchestration.Node {
	w.t.Helper()

	n, err := w.svc.GetNode(w.t.Context(), id)
	require.NoError(w.t, err)

	return n
}

func (w *world) listed() []string {
	w.t.Helper()

	nodes, err := w.svc.ListNodes(w.t.Context())
	require.NoError(w.t, err)

	names := make([]string, 0, len(nodes))
	for _, n := range nodes {
		names = append(names, n.Name)
	}

	return names
}

var tokenInScript = regexp.MustCompile(`HYPOMNEMA_NODE_TOKEN='(hyp_node_v1_[A-Za-z0-9_-]+)'`)

// Scenario: the owner asks for a machine. The provider is asked for one in
// the provider's default region and size, with a first-boot script that
// installs the node from this control plane and carries a token that is the
// new node's. When the node says hello, the machine is ready.
func TestCreatedMachineJoinsWithItsOwnToken(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	n := w.create("build-1")

	require.NotNil(t, n.Machine)
	assert.Equal(t, orchestration.MachineProvisioning, n.Machine.State)
	assert.Equal(t, "i-"+n.ID, n.Machine.ResourceID)

	require.Len(t, w.cloud.specs, 1)
	spec := w.cloud.specs[0]
	assert.Equal(t, "ap-southeast-1", spec.Region)
	assert.Equal(t, "t3.medium", spec.Size)
	assert.NotEmpty(t, spec.RequestID)
	assert.Contains(t, spec.UserData, "'"+publicURL+"/install/node.sh'")

	found := tokenInScript.FindStringSubmatch(spec.UserData)
	require.Len(t, found, 2, "the script sets the node's token")

	owner, _, err := w.svc.AuthenticateNodeToken(t.Context(), found[1])
	require.NoError(t, err)
	assert.Equal(t, n.ID, owner.ID)

	require.NoError(t, w.svc.NodeHello(t.Context(), n.ID, orchestration.Hello{WorktreeRoot: "/home/hypomnema/wt"}))
	assert.Equal(t, orchestration.MachineReady, w.node(n.ID).Machine.State)
}

// Scenario: the first-boot script, of a plain machine and of one that holds
// an Android emulator, is run by sh on the new machine, where nobody sees a
// syntax error.
func TestFirstBootScriptIsValidShell(t *testing.T) {
	t.Parallel()

	sh, err := exec.LookPath("sh")
	if err != nil {
		t.Skip("no sh on this machine")
	}

	for _, device := range []string{"", machines.DeviceAndroid} {
		script, err := machines.FirstBoot(publicURL, "hyn_it's-quoted", device)
		require.NoError(t, err)

		cmd := exec.CommandContext(t.Context(), sh, "-n") //nolint:gosec // G204: the sh found on PATH, a fixed flag
		cmd.Stdin = strings.NewReader(script)
		out, err := cmd.CombinedOutput()
		require.NoError(t, err, device+": "+string(out))
	}
}

// Scenario (PR #2030 P1): a new machine's first-boot script installs netcat-openbsd so `nc` is on PATH for
// `agy --ide-mcp-port` (oh-my-pi host.ts:877). Ubuntu 24.04 minimal images do not ship `nc` by default.
func TestFirstBootInstallsNetcatForAgyRelay(t *testing.T) {
	t.Parallel()

	script, err := machines.FirstBoot(publicURL, "hyn_token", "")
	require.NoError(t, err)
	assert.Contains(t, script, "netcat-openbsd")
}

// Scenario: the owner asks for a machine that holds an Android emulator and
// names no size. The provider is asked for the size the emulator was tried
// on, not the provider's default, with a first-boot script that installs
// what the emulator needs, puts the node's user in kvm, and installs the
// node as one that holds a device. A plain machine's script does none of it.
func TestDeviceMachineInstallsWhatTheEmulatorNeeds(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)

	_, err := w.mgr.Create(t.Context(), machines.NewMachine{
		Name: "phone", Provider: "aws", Device: machines.DeviceAndroid,
	})
	require.NoError(t, err)
	w.create("build-1")

	require.Len(t, w.cloud.specs, 2)
	device, plain := w.cloud.specs[0], w.cloud.specs[1]

	assert.Equal(t, machines.DeviceAndroid, device.Device)
	assert.Equal(t, machines.AWSDeviceSize, device.Size)
	assert.Equal(t, "t3.medium", plain.Size)
	assert.Empty(t, plain.Device)

	for _, want := range []string{
		"xvfb mesa-utils libgl1-mesa-dri libegl-mesa0", "libasound2t64 unzip", `usermod -aG kvm "$user"`,
		"--device 'android'",
	} {
		assert.Contains(t, device.UserData, want)
		assert.NotContains(t, plain.UserData, want)
	}

	// The user joins kvm before its manager starts, or the node's service would not have the group.
	assert.Less(t, strings.Index(device.UserData, "usermod -aG kvm"), strings.Index(device.UserData, "systemctl start"))
}

// Scenario: the owner names a device no machine can hold. Nothing is
// created and no node is listed.
func TestCreateRefusesADeviceNoMachineHolds(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)

	_, err := w.mgr.Create(t.Context(), machines.NewMachine{Name: "phone", Provider: "aws", Device: "ios"})
	require.ErrorIs(t, err, orchestration.ErrInvalid)
	assert.Empty(t, w.listed())
	assert.Empty(t, w.cloud.specs)
}

// Scenario: a create that cannot work is refused before a node or a machine
// exists: no public https URL for the machine to call, a size the provider
// does not offer, or a provider at its limit.
func TestCreateIsRefusedBeforeAnythingExists(t *testing.T) {
	t.Parallel()

	for _, url := range []string{"", "http://hypomnema.example", "https://user@hypomnema.example"} {
		w := newWorld(t, url)

		_, err := w.mgr.Create(t.Context(), machines.NewMachine{Name: "build-1", Provider: "aws"})
		require.ErrorIs(t, err, orchestration.ErrInvalid, url)
		require.ErrorIs(t, err, machines.ErrNoPublicURL, url)
		assert.Empty(t, w.listed())
		assert.Empty(t, w.cloud.specs)
	}

	w := newWorld(t, publicURL)
	w.cloud.validate = errors.New("instance type t9.huge is not offered in this region")

	_, err := w.mgr.Create(t.Context(), machines.NewMachine{Name: "build-1", Provider: "aws", Size: "t9.huge"})
	require.ErrorIs(t, err, orchestration.ErrInvalid)
	assert.Empty(t, w.listed())

	w.cloud.validate = nil
	w.create("build-1")
	w.create("build-2")

	_, err = w.mgr.Create(t.Context(), machines.NewMachine{Name: "build-3", Provider: "aws"})
	require.ErrorIs(t, err, orchestration.ErrUnavailable)
	assert.Equal(t, []string{"build-1", "build-2"}, w.listed())
	assert.Len(t, w.cloud.specs, 2)
}

// Scenario: the provider refuses the create. The node stays listed as
// failed with the provider's reason, and removing it asks the provider to
// destroy whatever it may have made before the node is forgotten.
func TestRefusedCreateLeavesAFailedNodeTheOwnerRemoves(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	w.cloud.createErr = errors.New("VcpuLimitExceeded")

	n, err := w.mgr.Create(t.Context(), machines.NewMachine{Name: "build-1", Provider: "aws"})
	require.ErrorContains(t, err, "VcpuLimitExceeded")
	require.NotNil(t, n.Machine)
	assert.Equal(t, orchestration.MachineProvisionFailed, n.Machine.State)
	assert.Contains(t, n.Machine.Error, "VcpuLimitExceeded")

	require.NoError(t, w.mgr.Remove(t.Context(), n.ID))
	assert.Equal(t, 1, w.cloud.deletes)
	assert.Empty(t, w.listed())
}

// Scenario: the owner removes a provider's node while the provider is down.
// The node stops working at once but stays listed as not destroyed; nothing
// forgets it, the provider is not asked again before the wait is over, and
// once the provider answers the machine is destroyed and the node is gone.
func TestRemoveKeepsTheNodeUntilTheMachineIsDestroyed(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	n := w.create("build-1")
	token := tokenInScript.FindStringSubmatch(w.cloud.specs[0].UserData)[1]

	require.ErrorIs(t, w.svc.RemoveNode(t.Context(), n.ID), orchestration.ErrConflict,
		"a plain removal would leave the machine running")
	require.ErrorIs(t, w.svc.RemoveMachineProvider(t.Context(), w.provider.ID), orchestration.ErrConflict)

	w.cloud.deleteErr = errors.New("RequestLimitExceeded")
	require.ErrorContains(t, w.mgr.Remove(t.Context(), n.ID), "RequestLimitExceeded")

	got := w.node(n.ID)
	assert.Equal(t, orchestration.MachineDeleteFailed, got.Machine.State)
	assert.Equal(t, orchestration.NodeDrained, got.Status)
	assert.Contains(t, got.Machine.Error, "RequestLimitExceeded")

	_, _, err := w.svc.AuthenticateNodeToken(t.Context(), token)
	require.ErrorIs(t, err, orchestration.ErrNotFound)

	w.cloud.deleteErr = nil
	w.clock.now = w.clock.now.Add(10 * time.Second)
	require.NoError(t, w.mgr.Settle(t.Context()))
	assert.Equal(t, 1, w.cloud.deletes, "not asked again before the wait is over")
	assert.Equal(t, []string{"build-1"}, w.listed())

	w.clock.now = w.clock.now.Add(time.Minute)
	require.NoError(t, w.mgr.Settle(t.Context()))
	assert.Empty(t, w.listed())
	assert.Empty(t, w.cloud.machines)

	require.NoError(t, w.svc.RemoveMachineProvider(t.Context(), w.provider.ID))
}

// Scenario: a node the owner installed is removed through the same door and
// no provider is involved.
func TestRemoveOfAnOwnNodeAsksNoProvider(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	own, _, err := w.svc.AddNode(t.Context(), "zm", 0)
	require.NoError(t, err)
	assert.Nil(t, own.Machine)

	require.NoError(t, w.mgr.Remove(t.Context(), own.ID))
	assert.Empty(t, w.listed())
	assert.Zero(t, w.cloud.deletes)
}

// Scenario: a machine never says hello. After the wait it is marked failed,
// still listed for the owner to remove; if it says hello after all, it is ready.
func TestMachineThatNeverSaysHelloIsMarkedFailed(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	n := w.create("build-1")

	w.clock.now = w.clock.now.Add(machines.HelloTimeout - time.Second)
	require.NoError(t, w.mgr.Settle(t.Context()))
	assert.Equal(t, orchestration.MachineProvisioning, w.node(n.ID).Machine.State)

	w.clock.now = w.clock.now.Add(time.Second)
	require.NoError(t, w.mgr.Settle(t.Context()))

	got := w.node(n.ID)
	assert.Equal(t, orchestration.MachineProvisionFailed, got.Machine.State)
	assert.Contains(t, got.Machine.Error, "did not say hello")

	require.NoError(t, w.svc.NodeHello(t.Context(), n.ID, orchestration.Hello{}))

	got = w.node(n.ID)
	assert.Equal(t, orchestration.MachineReady, got.Machine.State)
	assert.Empty(t, got.Machine.Error)
}

// Scenario: the control plane stopped between recording a node and hearing
// the provider's answer. Later the provider is asked: a machine it made for
// the node is taken up, and a node it has nothing for is marked failed.
func TestCreateCutShortIsSettledFromTheProvider(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	begin := func(name string) orchestration.Node {
		n, _, _, err := w.svc.BeginMachine(t.Context(), orchestration.NewMachine{
			Name: name, ProviderID: w.provider.ID, Region: "ap-southeast-1", Size: "t3.medium",
		})
		require.NoError(t, err)

		return n
	}

	made, lost := begin("made"), begin("lost")
	w.cloud.machines[made.ID] = machines.Resource{ID: "i-made", NodeID: made.ID}

	require.NoError(t, w.mgr.Settle(t.Context()))
	assert.Empty(t, w.node(made.ID).Machine.ResourceID, "too young: its create may still be running")

	w.clock.now = w.clock.now.Add(3 * time.Minute)
	require.NoError(t, w.mgr.Settle(t.Context()))

	assert.Equal(t, "i-made", w.node(made.ID).Machine.ResourceID)
	assert.Equal(t, orchestration.MachineProvisioning, w.node(made.ID).Machine.State)
	assert.Equal(t, orchestration.MachineProvisionFailed, w.node(lost.ID).Machine.State)
}

// Scenario: the provider has a machine that no node stands for, which costs
// money and nothing destroys. A check names it and not the machines of live nodes.
func TestCheckNamesMachinesNoNodeStandsFor(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	w.create("build-1")
	w.cloud.machines["nod_gone"] = machines.Resource{ID: "i-orphan", NodeID: "nod_gone"}

	orphans, err := w.mgr.Check(t.Context(), "aws")
	require.NoError(t, err)
	require.Len(t, orphans, 1)
	assert.Equal(t, "i-orphan", orphans[0].ID)
}

// ready is a machine that was created and whose node has said hello.
func (w *world) ready(name string) orchestration.Node {
	w.t.Helper()

	n := w.create(name)
	require.NoError(w.t, w.svc.NodeHello(w.t.Context(), n.ID, orchestration.Hello{WorktreeRoot: "/home/hypomnema/wt"}))

	return w.node(n.ID)
}

// Scenario: the owner stops a machine to stop paying for it and starts it
// again later. Stopped, the machine is off at the provider and its node,
// still listed, takes no work; started, the machine counts as on once its
// node says hello. The node's status is the owner's drain, which a stop and a
// start leave as it was: active here (issue #844). A stopped machine can
// still be removed.
func TestStoppedMachineKeepsItsNodeAndStartsAgain(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	n := w.ready("build-1")

	stopped, err := w.mgr.Stop(t.Context(), n.ID)
	require.NoError(t, err)
	assert.Equal(t, orchestration.MachineStopped, stopped.Machine.Power)
	assert.Equal(t, orchestration.NodeActive, stopped.Status)
	assert.True(t, w.cloud.off[n.ID])
	assert.Equal(t, []string{"build-1"}, w.listed())

	_, err = w.mgr.Stop(t.Context(), n.ID)
	require.ErrorIs(t, err, orchestration.ErrConflict, "it is already stopped")

	started, err := w.mgr.Start(t.Context(), n.ID)
	require.NoError(t, err)
	assert.Equal(t, orchestration.MachineStarting, started.Machine.Power)
	assert.Equal(t, orchestration.NodeActive, started.Status)
	assert.False(t, w.cloud.off[n.ID])

	require.NoError(t, w.svc.NodeHello(t.Context(), n.ID, orchestration.Hello{}))
	assert.Empty(t, w.node(n.ID).Machine.Power)
	assert.Equal(t, orchestration.NodeActive, w.node(n.ID).Status)

	_, err = w.mgr.Stop(t.Context(), n.ID)
	require.NoError(t, err)
	require.NoError(t, w.mgr.Remove(t.Context(), n.ID))
	assert.Empty(t, w.listed())
	assert.Empty(t, w.cloud.machines)
}

// Scenario: only a provider's machine that is ready and on can be stopped,
// and only a stopped one started: not the owner's own machine, and not one
// that is still being created.
func TestStopAndStartAreRefusedWhereTheyMeanNothing(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	own, _, err := w.svc.AddNode(t.Context(), "zm", 0)
	require.NoError(t, err)

	fresh := w.create("build-1")

	for _, id := range []string{own.ID, fresh.ID} {
		_, err := w.mgr.Stop(t.Context(), id)
		require.ErrorIs(t, err, orchestration.ErrConflict)

		_, err = w.mgr.Start(t.Context(), id)
		require.ErrorIs(t, err, orchestration.ErrConflict)
	}

	assert.Empty(t, w.cloud.off)
	assert.Equal(t, orchestration.NodeActive, w.node(own.ID).Status)
}

// Scenario: the owner drained a machine's node to keep work off it, and the
// machine is stopped and started again, by the owner or by the phone's idle
// stop and its wake, which take the same path (issue #844). The node comes
// back drained, as a Kubernetes cordon and a Nomad node's scheduling
// eligibility outlast a node's restart; only the owner's resume makes it
// active again.
func TestAStopAndAStartKeepTheOwnersDrain(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	n := w.ready("phone")
	require.NoError(t, w.svc.DrainNode(t.Context(), n.ID))

	for range 2 {
		stopped, err := w.mgr.Stop(t.Context(), n.ID)
		require.NoError(t, err)
		assert.Equal(t, orchestration.NodeDrained, stopped.Status)

		started, err := w.mgr.Start(t.Context(), n.ID)
		require.NoError(t, err)
		assert.Equal(t, orchestration.NodeDrained, started.Status)

		require.NoError(t, w.svc.NodeHello(t.Context(), n.ID, orchestration.Hello{}))
		assert.Empty(t, w.node(n.ID).Machine.Power)
		assert.Equal(t, orchestration.NodeDrained, w.node(n.ID).Status)
	}

	require.NoError(t, w.svc.ResumeNode(t.Context(), n.ID))
	assert.Equal(t, orchestration.NodeActive, w.node(n.ID).Status)
}

// Scenario: the provider is down when the owner stops a machine. The node
// already takes no work and says why the machine is not stopped; the
// provider is asked again and the machine is stopped once it answers. The
// same holds for a start.
func TestStopAndStartAreAskedAgainUntilTheProviderActs(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	n := w.ready("build-1")

	w.cloud.stopErr = errors.New("RequestLimitExceeded")

	got, err := w.mgr.Stop(t.Context(), n.ID)
	require.ErrorContains(t, err, "RequestLimitExceeded")
	assert.Equal(t, orchestration.MachineStopping, got.Machine.Power)
	assert.Contains(t, got.Machine.Error, "RequestLimitExceeded")
	assert.Equal(t, orchestration.NodeActive, got.Status, "the machine's power, not a drain, keeps work off it")

	w.cloud.stopErr = nil
	require.NoError(t, w.mgr.Settle(t.Context()))

	got = w.node(n.ID)
	assert.Equal(t, orchestration.MachineStopped, got.Machine.Power)
	assert.Empty(t, got.Machine.Error)

	w.cloud.startErr = errors.New("InsufficientInstanceCapacity")

	got, err = w.mgr.Start(t.Context(), n.ID)
	require.ErrorContains(t, err, "InsufficientInstanceCapacity")
	assert.Equal(t, orchestration.MachineStarting, got.Machine.Power)
	assert.True(t, w.cloud.off[n.ID])

	w.cloud.startErr = nil
	require.NoError(t, w.mgr.Settle(t.Context()))
	assert.False(t, w.cloud.off[n.ID])
}

// Scenario: the settle loop finds a machine being stopped while the stop
// that was asked (the phone's idle stop, or the owner's) still waits for the
// provider. The loop leaves it to that stop: the provider is asked once, and
// neither fails (issues #417 and #538).
func TestAStopAndTheSettleLoopAtOnceBothSucceed(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	n := w.ready("phone")

	var settleErr error

	w.cloud.whileStopping = func() { settleErr = w.mgr.Settle(t.Context()) }

	got, err := w.mgr.Stop(t.Context(), n.ID)
	require.NoError(t, err)
	require.NoError(t, settleErr)
	assert.Equal(t, orchestration.MachineStopped, got.Machine.Power)
	assert.True(t, w.cloud.off[n.ID])
	assert.Equal(t, 1, w.cloud.stops)
}

// Scenario: the settle loop lists two machines being stopped. While it stops
// the first, the stop asked for the second ends and the owner starts that
// machine again. When the loop reaches it, it acts on the machine as it is
// now, being started, and does not stop the machine the owner just started
// (issue #538).
func TestTheSettleLoopDoesNotStopAMachineStartedSinceItsList(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	first := w.ready("build-1")
	w.clock.now = w.clock.now.Add(time.Second) // The loop lists the machines by age: the first is settled first.
	second := w.ready("build-2")

	w.cloud.stopErr = errors.New("RequestLimitExceeded")

	for _, n := range []orchestration.Node{first, second} {
		_, err := w.mgr.Stop(t.Context(), n.ID)
		require.Error(t, err)
	}

	w.cloud.stopErr = nil

	var startErr error

	w.cloud.whileStopping = func() {
		// The stop asked for the second machine ends, and the owner starts it again.
		w.cloud.off[second.ID] = true
		require.NoError(t, w.svc.MachineStopped(t.Context(), second.ID))
		_, startErr = w.mgr.Start(t.Context(), second.ID)
	}

	require.NoError(t, w.mgr.Settle(t.Context()))
	require.NoError(t, startErr)

	assert.True(t, w.cloud.off[first.ID])
	assert.False(t, w.cloud.off[second.ID], "the machine the owner started is on")
	assert.Equal(t, orchestration.MachineStarting, w.node(second.ID).Machine.Power)
}

// Scenario: while the owner's stop of a machine waits for the provider, the
// settle loop passes and the owner starts the machine again. The loop leaves
// the machine to the stop, and the start waits for the stop to end and then
// starts it: no stop lands after the start (issue #538).
func TestAStartWaitsForAStopOfTheSameMachine(t *testing.T) {
	t.Parallel()

	w := newWorld(t, publicURL)
	n := w.ready("build-1")

	var settleErr error

	started := make(chan error, 1)

	w.cloud.whileStopping = func() {
		settleErr = w.mgr.Settle(t.Context())

		go func() {
			_, err := w.mgr.Start(t.Context(), n.ID)
			started <- err
		}()

		// Without one step per machine the start runs now; with it, it waits for this stop.
		select {
		case err := <-started:
			started <- err
		case <-time.After(200 * time.Millisecond):
		}
	}

	_, stopErr := w.mgr.Stop(t.Context(), n.ID)
	require.NoError(t, stopErr)
	require.NoError(t, settleErr)
	require.NoError(t, <-started)

	assert.False(t, w.cloud.off[n.ID], "the machine the owner started is on")
	assert.Equal(t, orchestration.MachineStarting, w.node(n.ID).Machine.Power)
	assert.Equal(t, 1, w.cloud.stops)
}
