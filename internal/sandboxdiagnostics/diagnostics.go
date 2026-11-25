// Package sandboxdiagnostics collects numeric observations from owned test guests.
package sandboxdiagnostics

import (
	"bytes"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"syscall"
	"testing"
)

// Read only the failed fixture's documented HOME/XDG paths. These observations
// supplement the original native failure reported by preparation.
// There is no service command, initialization retry or upstream schema parser.
// Credential redaction is by construction: stdout contains numbers only; paths,
// log lines, exception messages and environment values never leave the guest.
const Script = `import json,os,pathlib,stat
home=pathlib.Path.home()
data=pathlib.Path(os.environ.get("XDG_DATA_HOME",home/".local/share"))/"opencode"
state=pathlib.Path(os.environ.get("XDG_STATE_HOME",home/".local/state"))/"opencode"
config=pathlib.Path(os.environ.get("XDG_CONFIG_HOME",home/".config"))/"opencode"
def metadata(path):
    result={}
    try:
        s=path.lstat()
        result.update(mode=stat.S_IMODE(s.st_mode),uid=s.st_uid,gid=s.st_gid,bytes=s.st_size,modified=s.st_mtime_ns,regular=int(stat.S_ISREG(s.st_mode)),symlink=int(stat.S_ISLNK(s.st_mode)))
    except OSError as e:
        result["stat_errno"]=e.errno
    try:
        s=os.statvfs(path)
        result.update(free_bytes=s.f_bavail*s.f_frsize,free_inodes=s.f_favail,readonly=int(bool(s.f_flag & os.ST_RDONLY)))
    except OSError as e:
        result["space_errno"]=e.errno
    return result
log=data/"log/opencode.log"
result={"uid":os.getuid(),"gid":os.getgid(),"home":metadata(home),"temporary":metadata(pathlib.Path("/tmp")),"data":metadata(data),"database":metadata(data/"opencode.db"),"state":metadata(state),"config":metadata(config),"log":metadata(log)}
# Guest kernel counters are facts at failure time, not a host-pressure diagnosis.
def oom_kills(lines):
    # Some guest kernels omit this counter. -1 means unavailable, not zero kills.
    # This includes the microsandbox guest kernel used by CI.
    return next((int(line.split()[1]) for line in lines if line.startswith("oom_kill ")), -1)
try:
    result["oom_kills"]=oom_kills(pathlib.Path("/proc/vmstat").read_text().splitlines())
except OSError as e:
    result["vmstat_errno"]=e.errno
print(json.dumps(result))
`

type PathMetadata struct {
	Mode, UID, GID, Bytes, Modified, Regular, Symlink, Readonly int64
	StatErrno                                                   int64 `json:"stat_errno"`
	SpaceErrno                                                  int64 `json:"space_errno"`
	FreeBytes                                                   int64 `json:"free_bytes"`
	FreeInodes                                                  int64 `json:"free_inodes"`
}

type Report struct {
	UID, GID                                            int64
	Home, Temporary, Data, Database, State, Config, Log PathMetadata
	OOMKills                                            int64 `json:"oom_kills"`
	VMStatErrno                                         int64 `json:"vmstat_errno"`
}

func Collect(run func(string) ([]byte, error)) (Report, error) {
	// Do not print command output on failure: msb or Python errors may contain
	// guest output. Decode only the numeric projection, including on success.
	output, err := run(Script)
	if err != nil {
		return Report{}, errors.New("OpenCode failure diagnostics unavailable: guest observation command failed")
	}
	var report Report
	if err := json.Unmarshal(output, &report); err != nil {
		return Report{}, errors.New("OpenCode failure diagnostics unavailable: invalid numeric report")
	}
	return report, nil
}

func Log(t *testing.T, run func(string) ([]byte, error)) {
	t.Helper()
	report, err := Collect(run)
	if err != nil {
		t.Log(err)
		return
	}
	t.Logf("OpenCode failure expected-path diagnostics: %+v", report)
}

// Fail observes the still-running fixture synchronously, before Fatal starts its
// cleanup. Diagnostic failures never replace or suppress the preparation failure.
func Fail(t *testing.T, failure error, run func(string) ([]byte, error)) {
	t.Helper()
	Log(t, run)
	t.Fatal(failure)
}

// Check exercises the collector with real Python and filesystem operations.
func Check(t *testing.T) {
	home := t.TempDir()
	data := filepath.Join(home, "data", "opencode")
	log := filepath.Join(data, "log", "opencode.log")
	if err := os.MkdirAll(filepath.Dir(log), 0o700); err != nil {
		t.Fatal(err)
	}
	const secret = "sentinel-credential-must-not-be-logged"
	if err := os.WriteFile(log, []byte("token="+secret+" SQLITE_CANTOPEN EACCES\nunknown="+secret), 0o600); err != nil {
		t.Fatal(err)
	}
	observe := func() Report {
		t.Helper()
		// Kernel event counters vary by configuration; exercise the actual parser
		// with both layouts as well as reading the real filesystem below.
		command := exec.CommandContext(t.Context(), "python3", "-c", Script+"\nassert oom_kills(['nr_free_pages 42']) == -1\nassert oom_kills(['oom_kill 4']) == 4\n")
		command.Env = []string{"HOME=" + home, "XDG_DATA_HOME=" + filepath.Dir(data), "XDG_STATE_HOME=" + filepath.Join(home, secret), "XDG_CONFIG_HOME=" + filepath.Join(home, secret)}
		output, err := command.Output()
		if err != nil {
			t.Fatal("diagnostic script failed")
		}
		if bytes.Contains(output, []byte(secret)) || bytes.Contains(output, []byte(home)) {
			t.Fatal("diagnostics exposed a credential or path")
		}
		var report Report
		if err := json.Unmarshal(output, &report); err != nil {
			t.Fatal("diagnostics did not produce a numeric report")
		}
		return report
	}
	report := observe()
	if report.Log.Regular != 1 || report.Log.Mode != 0o600 || report.Log.Bytes == 0 || report.Home.FreeBytes <= 0 || report.Database.StatErrno != int64(syscall.ENOENT) || report.State.StatErrno != int64(syscall.ENOENT) {
		t.Fatalf("incorrect filesystem/log observations: %+v", report)
	}
	if err := os.Remove(log); err != nil {
		t.Fatal(err)
	}
	report = observe()
	if report.Log.StatErrno != int64(syscall.ENOENT) {
		t.Fatalf("diagnostics did not report an absent log: %+v", report)
	}
	if err := syscall.Mkfifo(log, 0o600); err != nil {
		t.Fatal(err)
	}
	report = observe()
	if report.Log.Regular != 0 || report.Log.StatErrno != 0 {
		t.Fatalf("diagnostics did not report a nonregular log without reading it: %+v", report)
	}
}
