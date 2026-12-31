package sandbox

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/errordlien/honeycomb/internal/docker"
)

// fake is a Docker without gVisor whose containers answer at once.
type fake struct {
	mu      sync.Mutex
	specs   []docker.ContainerSpec
	seen    string // the job a container found
	folder  string // and what was kept for it
	reply   string
	code    int
	removed []string
	hold    chan struct{}
}

func (f *fake) Create(_ context.Context, s docker.ContainerSpec) (string, error) {
	if s.Limits.Runtime != "" {
		return "", errors.New("unknown or invalid runtime name: runsc")
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	f.specs = append(f.specs, s)
	dir, _, _ := strings.Cut(s.Binds[0], ":")
	job, _ := os.ReadFile(filepath.Join(dir, "job.json"))
	code, _ := os.ReadFile(filepath.Join(dir, "code"))
	file, _ := os.ReadFile(filepath.Join(dir, "files", "a.csv"))
	folder, _ := os.ReadFile(filepath.Join(dir, "folder.tgz"))
	f.folder = string(folder)
	f.seen = string(job) + string(code) + string(file)
	return s.Name, nil
}
func (f *fake) Start(context.Context, string) error { return nil }
func (f *fake) Wait(ctx context.Context, _ string) (int, error) {
	if f.hold != nil {
		<-f.hold
	}
	return f.code, nil
}
func (f *fake) Remove(_ context.Context, id string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.removed = append(f.removed, id)
	return nil
}
func (f *fake) Output(context.Context, string, int64) ([]byte, error) { return []byte(f.reply), nil }
func (f *fake) List(context.Context) ([]docker.ContainerSummary, error) {
	mine := map[string]string{docker.ManagedLabel: "true", label: "true"}
	return []docker.ContainerSummary{{ID: "old", Labels: mine}, {ID: "synapse", Labels: map[string]string{docker.ManagedLabel: "true"}}}, nil
}

func TestRun(t *testing.T) {
	dir := t.TempDir()
	f := &fake{reply: `{"exitCode":0,"output":"hi","files":[{"name":"b.csv","data":"Yg=="}]}`}
	r := New(f, dir, dir)
	res, err := r.Run(t.Context(), "@a:x", Job{Language: "python", Code: "print()", Files: []File{{"a.csv", []byte("1,2")}}}, nil)
	if err != nil || res.Output != "hi" || string(res.Files[0].Data) != "b" {
		t.Fatal(res, err)
	}
	if f.seen != `{"keep":false,"language":"python","look":[],"seconds":60}print()1,2` {
		t.Error("the container found", f.seen)
	}
	s := f.specs[0]
	if s.Network != "none" || !s.Limits.ReadOnly || s.Limits.Memory == 0 || s.Limits.Pids == 0 || len(s.Binds) != 1 || !strings.HasSuffix(s.Binds[0], ":ro") {
		t.Errorf("not closed off: %+v %+v", s, s.Limits)
	}
	if r.Strong() || len(f.removed) != 1 {
		t.Error("strong:", r.Strong(), "removed:", f.removed)
	}
	if left, _ := os.ReadDir(dir); len(left) != 0 {
		t.Error("left on disk:", left)
	}

	f.reply, f.code = "", 137
	if _, err := r.Run(t.Context(), "@a:x", Job{Language: "bash", Code: "x"}, nil); !errors.As(err, new(BadRequest)) || !strings.Contains(err.Error(), "memory") {
		t.Error(err)
	}
	r.Clean(t.Context())
	if !slices.Contains(f.removed, "old") || slices.Contains(f.removed, "synapse") {
		t.Error("cleaned up", f.removed)
	}
}

func TestRefuses(t *testing.T) {
	r := New(&fake{}, t.TempDir(), "")
	big := File{"a", make([]byte, MaxFileBytes+1)}
	for name, j := range map[string]Job{
		"language": {Language: "perl", Code: "x"},
		"nothing":  {Language: "bash", Code: " "},
		"path":     {Language: "bash", Code: "x", Files: []File{{Name: "../x"}}},
		"windows":  {Language: "bash", Code: "x", Files: []File{{Name: `a\b`}}},
		"hidden":   {Language: "bash", Code: "x", Files: []File{{Name: ".code.mjs"}}},
		"twice":    {Language: "bash", Code: "x", Files: []File{{Name: "a"}, {Name: "a"}}},
		"big":      {Language: "bash", Code: "x", Files: []File{big}},
	} {
		if _, err := r.Run(t.Context(), "", j, nil); !errors.As(err, new(BadRequest)) {
			t.Errorf("%s: %v", name, err)
		}
	}
}

func TestTakesTurns(t *testing.T) {
	f := &fake{reply: "{}", hold: make(chan struct{})}
	r := New(f, t.TempDir(), "")
	began := make(chan struct{}, 2)
	var running sync.WaitGroup
	for range perPerson {
		running.Go(func() {
			r.Run(context.Background(), "@a:x", Job{Language: "bash", Code: "x"}, func() { began <- struct{}{} })
		})
		<-began
	}
	ctx, stop := context.WithCancel(t.Context())
	stop()
	if _, err := r.Run(ctx, "@a:x", Job{Language: "bash", Code: "x"}, nil); !errors.Is(err, ErrBusy) {
		t.Error("a third at once:", err)
	}
	close(f.hold)
	running.Wait()
}

// TestReal runs the image itself: HONEYCOMB_SANDBOX_IMAGE=... go test ./internal/sandbox
func TestReal(t *testing.T) {
	if os.Getenv("HONEYCOMB_SANDBOX_IMAGE") == "" {
		t.Skip("no image to try")
	}
	d, err := docker.New()
	if err != nil {
		t.Fatal(err)
	}
	dir := t.TempDir()
	r := New(d, dir, dir)
	run := func(language, code string, seconds int, files ...File) *Result {
		t.Helper()
		res, err := r.Run(t.Context(), "@a:x", Job{Language: language, Code: code, Seconds: seconds, Files: files}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	names := func(r *Result) string {
		var out []string
		for _, f := range r.Files {
			out = append(out, f.Name)
		}
		return strings.Join(out, " ")
	}
	csv := File{"a.csv", []byte("x,y\n1,2\n3,5\n")}

	t.Run("data", func(t *testing.T) {
		t.Parallel()
		res := run("python", "import pandas as pd, matplotlib.pyplot as plt\ndf = pd.read_csv('a.csv')\ndf.plot(); plt.show()\ndf.to_excel('out.xlsx')\ndf.y.sum()", 0, csv)
		if res.Output != "7\n" || names(res) != "chart-1.png out.xlsx" {
			t.Errorf("%q %s", res.Output, names(res))
		}
	})
	t.Run("errors", func(t *testing.T) {
		t.Parallel()
		res := run("python", "x = 1\nraise ValueError('no')", 0)
		if res.ExitCode != 1 || !strings.Contains(res.Output, `File "code.py", line 2`) || strings.Contains(res.Output, "cell.py") {
			t.Errorf("%+v", res)
		}
	})
	t.Run("javascript", func(t *testing.T) {
		t.Parallel()
		if res := run("javascript", "import fs from 'fs'; fs.appendFileSync('a.csv', '4,4'); console.log(1+1)", 0, csv); res.Output != "2\n" || names(res) != "a.csv" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("documents", func(t *testing.T) {
		t.Parallel()
		// The way Claude's own instructions say: unpack, change the parts, pack,
		// check, and look at the pages, a step at a time in one folder.
		step := func(language, code string, look ...string) *Result {
			t.Helper()
			res, err := r.Run(t.Context(), "@d:x", Job{Language: language, Code: code, Seconds: 120, Session: "documents-0123456789", Look: look}, nil)
			if err != nil {
				t.Fatal(err)
			}
			if res.ExitCode != 0 || !res.Kept {
				t.Fatalf("%+v", res)
			}
			return res
		}
		res := step("python", `from docx import Document
from PIL import Image
Image.new("RGB", (60, 30), "red").save("old.png"); Image.new("RGB", (60, 30), "green").save("new.png")
d = Document(); d.add_paragraph("Brisbane"); d.add_picture("old.png"); d.save("in.docx")
import matplotlib.pyplot as plt
plt.plot([1, 2]); plt.show()`, "outputs/chart-1.png")
		if !res.Fresh || names(res) != "outputs/chart-1.png" || len(res.Looks) != 1 {
			t.Errorf("%+v", res)
		}
		res = step("bash", `set -e
test -s /skills/docx/LICENSE.txt; cat /skills/{docx,pptx,xlsx,pdf}/SKILL.md > /dev/null
pandoc -t markdown in.docx
python -c "import sys,zipfile; zipfile.ZipFile(sys.argv[1]).extractall('unpacked')" in.docx
python /skills/docx/scripts/merge_runs.py unpacked/`)
		if res.Fresh || !strings.Contains(res.Output, "Brisbane") || len(res.Files) != 0 {
			t.Errorf("%+v", res)
		}
		res = step("bash", `set -e
cp new.png unpacked/word/media/image1.png
sed -i s/Brisbane/Queensland/ unpacked/word/document.xml
(cd unpacked && zip -qXrDy ../outputs/out.docx .)
python /skills/docx/scripts/office/validate.py outputs/out.docx --original in.docx
python /skills/docx/scripts/office/soffice.py --headless --convert-to pdf outputs/out.docx
pdftoppm -jpeg -r 100 out.pdf page
pdftotext out.pdf -; touch /tmp/fine`, "/work/page-*.jpg", "nothing.png")
		if names(res) != "outputs/out.docx" || len(res.Looks) != 1 || !strings.Contains(res.Output, "PASSED") || !strings.Contains(res.Output, "Queensland") || strings.Join(res.NotShown, " ") != "nothing.png" {
			t.Errorf("%+v", res)
		}
		res = step("javascript", `import sharp from 'sharp';
const pptxgen = require('pptxgenjs'), docx = require('docx');
const p = new pptxgen(), s = p.addSlide();
s.addText('Hello', { x: 1, y: 1, w: 5, h: 1, isTextBox: true });
await p.writeFile({ fileName: 'outputs/deck.pptx' });
await sharp({ create: { width: 9, height: 9, channels: 3, background: 'red' } }).png().toFile('dot.png');`)
		if names(res) != "outputs/deck.pptx" {
			t.Errorf("%+v", res)
		}
		res = step("bash", `set -e
python /skills/pptx/scripts/slide_text.py outputs/deck.pptx
python /skills/pptx/scripts/office/validate.py outputs/deck.pptx
python /skills/pptx/scripts/thumbnail.py outputs/deck.pptx thumbs
python -c "import openpyxl; w = openpyxl.Workbook(); w.active['A1'] = 2; w.active['B1'] = '=A1*21'; w.save('outputs/sum.xlsx')"
python /skills/xlsx/scripts/recalc.py outputs/sum.xlsx 60
python -c "import openpyxl; print('is', openpyxl.load_workbook('outputs/sum.xlsx', data_only=True).active['B1'].value)"
markitdown outputs/sum.xlsx; qpdf --check out.pdf; fc-match Calibri; fc-match "Bookman Old Style"; tesseract --version | head -1
python -c "import pdfplumber, pypdfium2, pdf2image, pytesseract"`, "thumbs.jpg")
		if names(res) != "outputs/sum.xlsx" || !strings.Contains(res.Output, "is 42") || !strings.Contains(res.Output, "Carlito") || len(res.Looks) != 1 {
			t.Errorf("%+v", res)
		}
	})
	t.Run("late", func(t *testing.T) {
		t.Parallel()
		if res := run("bash", "echo hi; (while true; do date > left; sleep 0.1; done) & sleep 100", 2); !res.TimedOut || res.Output != "hi\n" || names(res) != "left" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("a great deal", func(t *testing.T) {
		t.Parallel()
		res := run("python", "print('x' * 10_000_000)\nopen('big','wb').write(bytes(25_000_000))\nopen('ok','wb').write(__import__('os').urandom(19_000_000))\nNone", 0)
		if len(res.Output) > 101_000 || !strings.Contains(res.Output, "left out") || names(res) != "ok" || len(res.LeftOut) != 1 || len(res.Files[0].Data) != 19_000_000 {
			t.Error(len(res.Output), names(res), res.LeftOut)
		}
	})
	t.Run("memory", func(t *testing.T) {
		t.Parallel()
		res, err := r.Run(t.Context(), "@b:x", Job{Language: "python", Code: "x = []\nwhile True: x.append(bytearray(50_000_000))"}, nil)
		if err == nil && !strings.Contains(res.Output, "memory") {
			t.Errorf("%+v", res)
		}
		if err != nil && !errors.As(err, new(BadRequest)) {
			t.Error(err)
		}
	})
	t.Run("ways out", func(t *testing.T) {
		t.Parallel()
		res := run("bash", `id -u
grep -E 'CapEff|NoNewPrivs|Seccomp:' /proc/self/status | awk '{print $2}' | xargs
ls /sys/class/net
touch /opt/x /in/x 2>/dev/null && echo wrote
ls /var/run/docker.sock /data 2>/dev/null
kill -9 1; kill -STOP 1
ln -s /etc/passwd link; mkfifo pipe
for i in $(seq 1 135); do sleep 60 & done 2>/dev/null
echo still here`, 20)
		if !strings.HasPrefix(res.Output, "10001\n0000000000000000 1 2\nlo\n") || strings.Contains(res.Output, "wrote") || strings.Contains(res.Output, "docker.sock") || strings.Contains(res.Output, "/data") || names(res) != "" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("made-up answers", func(t *testing.T) {
		t.Parallel()
		// It can write where the answer goes. That only spoils its own.
		res, err := r.Run(t.Context(), "@c:x", Job{Language: "bash", Code: `head -c 1000 /dev/zero > /proc/1/fd/1 || echo no`}, nil)
		b, _ := json.Marshal(res)
		t.Log(string(b), err)
	})
}

func TestFolders(t *testing.T) {
	dir := t.TempDir()
	f := &fake{reply: `{"output":"hi","fresh":true,"kept":true,"folder":"Yg==","looks":[{"name":"p.png","data":"Yg=="}]}`}
	r := New(f, dir, dir)
	const session = "0123456789abcdef"
	run := func(user, session string) *Result {
		t.Helper()
		res, err := r.Run(t.Context(), user, Job{Language: "bash", Code: "x", Session: session, Look: []string{"p.png"}}, nil)
		if err != nil {
			t.Fatal(err)
		}
		return res
	}
	if res := run("@a:x", session); !res.Kept || string(res.Looks[0].Data) != "b" {
		t.Errorf("%+v", res)
	}
	if !strings.Contains(f.seen, `"keep":true`) || !strings.Contains(f.seen, `"look":["p.png"]`) || f.folder != "" {
		t.Error("the first found", f.seen, f.folder)
	}
	if run("@a:x", session); f.folder != "b" {
		t.Error("the second didn't find the folder")
	}
	if run("@b:x", session); f.folder != "" {
		t.Error("someone else found it")
	}
	// A run that failed leaves it as it was.
	f.reply, f.code = "", 137
	if _, err := r.Run(t.Context(), "@a:x", Job{Language: "bash", Code: "x", Session: session}, nil); err == nil {
		t.Error("no error")
	}
	f.reply, f.code = `{"kept":false}`, 0
	if run("@a:x", session); f.folder != "b" {
		t.Error("gone after a run that failed")
	}
	if run("@a:x", session); f.folder != "" {
		t.Error("kept, though the container couldn't")
	}

	f.reply = `{"kept":true,"folder":"Yg=="}`
	for i := range foldersEach + 3 {
		run("@a:x", fmt.Sprintf("0123456789abcdef-%d", i))
	}
	count := func() int { left, _ := os.ReadDir(filepath.Join(dir, "kept")); return len(left) }
	if n := count(); n != foldersEach+1 { // and the other person's
		t.Error("folders kept:", n)
	}
	r.Forget()
	if n := count(); n != 0 {
		t.Error("left after forgetting:", n)
	}
	// Turned off halfway through a run.
	f.hold = make(chan struct{})
	began, ended := make(chan struct{}), make(chan struct{})
	go func() {
		defer close(ended)
		r.Run(context.Background(), "@a:x", Job{Language: "bash", Code: "x", Session: session}, func() { close(began) })
	}()
	<-began
	r.Forget()
	close(f.hold)
	<-ended
	if n := count(); n != 0 {
		t.Error("kept by a run that was going:", n)
	}
	f.hold = nil
	// A full disk loses the folder and not the result.
	sum := sha256.Sum256([]byte("@a:x\x00" + session))
	os.MkdirAll(filepath.Join(dir, "kept", hex.EncodeToString(sum[:16])+".tgz.next"), 0o700)
	if res := run("@a:x", session); res.Kept {
		t.Error("kept in a folder that can't be written to")
	}
	if _, err := r.Run(t.Context(), "", Job{Language: "bash", Code: "x", Session: "../../etc/passwd"}, nil); !errors.As(err, new(BadRequest)) {
		t.Error(err)
	}
}
