package main

import (
	"bytes"
	"testing"

	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// Scenario: `hypomnema-node service` prints the LaunchAgent plist on darwin
// and the systemd user unit on linux.
func TestServiceSubcommandPrintsPlistOnDarwinAndUnitOnLinux(t *testing.T) { //nolint:paralleltest // mutates hostGOOS
	orig := hostGOOS
	t.Cleanup(func() { hostGOOS = orig })

	home := "/Users/example/.hypomnema-node"

	hostGOOS = "darwin"
	var darwinOut bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"service", "--home", home}, &darwinOut))
	assert.Contains(t, darwinOut.String(), "<!DOCTYPE plist")
	assert.Contains(t, darwinOut.String(), "<string>com.hypomnema.node</string>")
	assert.Contains(t, darwinOut.String(), "<string>"+home+"</string>")
	assert.NotContains(t, darwinOut.String(), "[Unit]")

	hostGOOS = "linux"
	var linuxOut bytes.Buffer
	require.NoError(t, run(t.Context(), []string{"service", "--home", home}, &linuxOut))
	assert.Contains(t, linuxOut.String(), "[Unit]")
	assert.Contains(t, linuxOut.String(), "ExecStart=")
	assert.Contains(t, linuxOut.String(), "--home "+home)
	assert.NotContains(t, linuxOut.String(), "<!DOCTYPE plist")
}
