package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"testing"

	epb "github.com/fabrizio2210/light-CICD/src/go/internal/proto/executor"
	"github.com/fabrizio2210/light-CICD/src/go/internal/rediswrapper"
	"github.com/go-redis/redismock/v8"
	"github.com/google/go-cmp/cmp"
	"google.golang.org/protobuf/encoding/prototext"
	"google.golang.org/protobuf/proto"
	"google.golang.org/protobuf/testing/protocmp"
)

func fakeExecCommand(command string, args ...string) *exec.Cmd {
	cs := []string{"-test.run=TestHelperProcess", "--", command}
	cs = append(cs, args...)
	cmd := exec.Command(os.Args[0], cs...)
	cmd.Env = []string{"GO_WANT_HELPER_PROCESS=1"}
	cmd.Stderr = os.Stderr
	cmd.Stdout = os.Stdout
	return cmd
}

type fakeWriter struct{}

func (f *fakeWriter) Write(path string, vlaue string) error {
	return nil
}

func (f *fakeWriter) CreateDir(string) error {
	return nil
}

func TestRunDocker(t *testing.T) {
	execCommand = fakeExecCommand
	defer func() { execCommand = exec.Command }()
	input := &epb.Execution{
		Id:        proto.String("123"),
		ProjectId: proto.String("222"),
		ScmUrl:    proto.String("https://github.com/example"),
		EnvironmentVariable: []*epb.EnvironmentVariable{
			{
				Name:  proto.String("VAR"),
				Value: proto.String("value"),
			},
		},
		DockerCapability: []string{*proto.String("CAPABILITY")},
		DockerImage:      proto.String("fabrizio2210/docker_light-default_container"),
		ImageUseDocker:   proto.Bool(true),
		Manual:           proto.Bool(true),
	}
	runner := &Docker{}
	runner.projects_dir = "/opt/data/projects"
	runner.projects_volume_string = "temp_projects_dir:/opt/data"
	runner.attachable_network = "light_cicd_dev_backends"
	fs := &fakeWriter{}
	cmd, err := runner.Run(input, os.Stdout, fs)
	if err != nil {
		t.Errorf("Expected nil error, got %v", err)
		t.FailNow()
	}
	err = cmd.Wait()
	if err != nil {
		t.Errorf("Expected nil error after execution, got %v", err)
	}
}

func TestHelperProcess(t *testing.T) {
	if os.Getenv("GO_WANT_HELPER_PROCESS") != "1" {
		return
	}

	// Checking arguments.
	want := []string{
		"docker",
		"run",
		"--env", "MANUAL_TRIGGER=1",
		"--env", "PROJECT_REPOSITORY=/opt/data/projects/222/repo",
		"--env", "REPOSITORY=/opt/data/projects/repo",
		"--env", "PROJECTS_VOLUME_STRING=temp_projects_dir:/opt/data",
		"--env", "LIGHTCICD_ATTACHABLE_NETWORK=light_cicd_dev_backends",
		"--env", "VAR=value",
		"--pull", "always",
		"--network", "light_cicd_dev_backends",
		"-v", "temp_projects_dir:/opt/data",
		"-v", "/var/run/docker.sock:/var/run/docker.sock",
		"--cap-add", "CAPABILITY",
		"fabrizio2210/docker_light-default_container",
		"bash", "-c",
		"cd $(mktemp -d); git clone --recurse-submodules https://github.com/example ; cd * ; ./CICD.sh",
	}
	diff := cmp.Diff(want, os.Args[3:])
	if diff != "" {
		fmt.Fprintf(os.Stderr, "Error, the arguments are different: %v", diff)
		os.Exit(2)
	}

	// some code to emulate output?
	// fmt.Fprintf(os.Stdout, dockerRunResult)

	os.Exit(0)
}

type trackingWriteCloser struct {
	bytes.Buffer
	closeCalls int
	closeErr   error
}

func (w *trackingWriteCloser) Close() error {
	w.closeCalls++
	return w.closeErr
}

type fakeDocker struct {
	arg    *epb.Execution
	output io.WriteCloser
	runErr error
}

func (d *fakeDocker) ProjectDir(e *epb.Execution) string {
	return ""
}

func (d *fakeDocker) ProjectRepoDir(e *epb.Execution) string {
	return ""
}

func (d *fakeDocker) CentralRepoDir() string {
	return ""
}

func (d *fakeDocker) ExecDir(e *epb.Execution) string {
	return ""
}

func (d *fakeDocker) Output(e *epb.Execution) (io.WriteCloser, error) {
	if d.output != nil {
		return d.output, nil
	}
	return &trackingWriteCloser{}, nil
}

func (d *fakeDocker) Run(e *epb.Execution, out io.Writer, fs Writer) (*exec.Cmd, error) {
	d.arg = e
	if d.runErr != nil {
		return nil, d.runErr
	}
	cmd := exec.Command("echo")
	cmd.Stdout = out
	cmd.Start()
	return cmd, nil
}

func testExecution() *epb.Execution {
	return &epb.Execution{
		Id:        proto.String("123"),
		ProjectId: proto.String("222"),
		EnvironmentVariable: []*epb.EnvironmentVariable{
			{
				Name:  proto.String("key"),
				Value: proto.String("value_of_env"),
			},
		},
	}
}

func queueTestExecution(t *testing.T, inputExecution *epb.Execution) {
	t.Helper()
	var redisMock redismock.ClientMock
	rediswrapper.RedisClient, redisMock = redismock.NewClientMock()
	text, err := prototext.Marshal(inputExecution)
	if err != nil {
		t.Fatalf("Error during proto conversion: %v", err)
	}
	redisMock.ExpectBLPop(0, "executions").SetVal([]string{"executions", string(text)})
	t.Cleanup(func() {
		if err := redisMock.ExpectationsWereMet(); err != nil {
			t.Errorf("Unmet Redis expectations: %v", err)
		}
	})
}

func TestWaitForJob(t *testing.T) {
	inputExecution := testExecution()
	queueTestExecution(t, inputExecution)
	output := &trackingWriteCloser{}
	fakeInterface := &fakeDocker{output: output}
	fakeWriter := &fakeWriter{}
	err := WaitForJob(context.Background(), fakeInterface, fakeWriter)
	if err != nil {
		t.Errorf("Error during execution of WaitForJob: %v", err)
	}
	diff := cmp.Diff(fakeInterface.arg, inputExecution, protocmp.Transform())
	if diff != "" {
		t.Errorf("Argument passed to WaitForJob is different: %v", diff)
	}
	if output.closeCalls != 1 {
		t.Errorf("Expected output writer to be closed once, got %d", output.closeCalls)
	}
	if got := output.String(); got == "" {
		t.Errorf("Expected child output to be written before closing the writer")
	}
}

func TestWaitForJobClosesOutputOnRunError(t *testing.T) {
	inputExecution := testExecution()
	queueTestExecution(t, inputExecution)
	runErr := errors.New("run failed")
	output := &trackingWriteCloser{}
	fakeInterface := &fakeDocker{output: output, runErr: runErr}

	err := WaitForJob(context.Background(), fakeInterface, &fakeWriter{})

	if !errors.Is(err, runErr) {
		t.Fatalf("Expected run error, got %v", err)
	}
	if output.closeCalls != 1 {
		t.Errorf("Expected output writer to be closed once, got %d", output.closeCalls)
	}
}

func TestWaitForJobReturnsCloseError(t *testing.T) {
	inputExecution := testExecution()
	queueTestExecution(t, inputExecution)
	closeErr := errors.New("close failed")
	output := &trackingWriteCloser{closeErr: closeErr}
	fakeInterface := &fakeDocker{output: output}

	err := WaitForJob(context.Background(), fakeInterface, &fakeWriter{})

	if !errors.Is(err, closeErr) {
		t.Fatalf("Expected close error, got %v", err)
	}
	if output.closeCalls != 1 {
		t.Errorf("Expected output writer to be closed once, got %d", output.closeCalls)
	}
}

func TestWaitForJobJoinsRunAndCloseErrors(t *testing.T) {
	inputExecution := testExecution()
	queueTestExecution(t, inputExecution)
	runErr := errors.New("run failed")
	closeErr := errors.New("close failed")
	output := &trackingWriteCloser{closeErr: closeErr}
	fakeInterface := &fakeDocker{output: output, runErr: runErr}

	err := WaitForJob(context.Background(), fakeInterface, &fakeWriter{})

	if !errors.Is(err, runErr) || !errors.Is(err, closeErr) {
		t.Fatalf("Expected both run and close errors, got %v", err)
	}
	if output.closeCalls != 1 {
		t.Errorf("Expected output writer to be closed once, got %d", output.closeCalls)
	}
}

func TestDockerOutputCreatesWritableFile(t *testing.T) {
	projectsDir := t.TempDir()
	runner := &Docker{projects_dir: projectsDir}
	input := &epb.Execution{
		Id:        proto.String("00000000000000000123"),
		ProjectId: proto.String("222"),
	}
	if err := os.MkdirAll(runner.ExecDir(input), 0o755); err != nil {
		t.Fatalf("Failed to create execution directory: %v", err)
	}

	output, err := runner.Output(input)
	if err != nil {
		t.Fatalf("Output returned error: %v", err)
	}
	if _, err := output.Write([]byte("build output")); err != nil {
		t.Fatalf("Write returned error: %v", err)
	}
	if err := output.Close(); err != nil {
		t.Fatalf("Close returned error: %v", err)
	}

	data, err := os.ReadFile(filepath.Join(runner.ExecDir(input), "output"))
	if err != nil {
		t.Fatalf("Failed to read output file: %v", err)
	}
	if string(data) != "build output" {
		t.Fatalf("Unexpected output file content: %q", data)
	}
}
