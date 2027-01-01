package sandbox

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/errordlien/honeycomb/internal/docker"
)

// TestRealWindows installs Windows and runs code in it. It needs Docker,
// /dev/kvm, 45 GB of disk and most of an hour. HONEYCOMB_WINDOWS_DIR is a
// folder to keep it in, so a second run can go without the installing.
func TestRealWindows(t *testing.T) {
	dir := os.Getenv("HONEYCOMB_WINDOWS_DIR")
	if dir == "" {
		t.Skip("no folder to install Windows in")
	}
	d, err := docker.New()
	if err != nil {
		t.Fatal(err)
	}
	runs := filepath.Join(dir, "runs")
	r := New(d, runs, runs)
	r.UseWindows(filepath.Join(dir, "windows"), filepath.Join(dir, "windows"))
	if !r.WindowsNow(t.Context()).Ready {
		began := time.Now()
		if err := r.BuildWindows(t.Context(), t.Logf); err != nil {
			t.Fatal(err)
		}
		for last := ""; ; time.Sleep(5 * time.Second) {
			s := r.WindowsNow(t.Context())
			if s.Detail != last {
				last = s.Detail
				t.Logf("%5.1f min: %s", time.Since(began).Minutes(), last)
			}
			if s.Ready && !s.Building {
				t.Logf("%5.1f min: %+v", time.Since(began).Minutes(), s)
				break
			}
			if !s.Building {
				t.Fatal("not installed")
			}
		}
	}
	t.Cleanup(func() {
		r.Clean(t.Context())
		if left, _ := d.Networks(t.Context(), label); len(left) > 0 {
			t.Error("networks are left:", left)
		}
	})
	run := func(job Job) *Result {
		t.Helper()
		if job.Language = "powershell"; job.System == "" {
			job.System = Windows
		}
		began := time.Now()
		res, err := r.Run(t.Context(), "@a:x", job, nil)
		if err != nil {
			t.Fatal(err)
		}
		said, _ := json.Marshal(res.Output)
		t.Logf("took %.0f s, the code %.1f, refused %q: %s", time.Since(began).Seconds(), res.Seconds, res.Refused, said)
		return res
	}

	t.Run("modules", func(t *testing.T) {
		res := run(Job{Code: `(Get-Command Get-ADUser).Parameters.ContainsKey('Identity')
foreach ($c in 'Get-GPO', 'Get-DnsServerZone', 'Get-DhcpServerv4Scope', 'Get-VM', 'Get-ClusterNode', 'Invoke-ScriptAnalyzer', 'Invoke-Pester') { if (-not (Get-Command $c -WarningAction Ignore -ErrorAction Ignore)) { "no $c" } }
powershell.exe -NoProfile -Command '"$($PSVersionTable.PSVersion.Major) $((Get-Command Get-GPO).Name)"'
Set-Content C:\mark 1
try { Invoke-WebRequest https://www.powershellgallery.com -TimeoutSec 10 } catch { 'no internet' }`})
		if res.ExitCode != 0 || res.Output != "True\n5 Get-GPO\nno internet\n" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("starts afresh", func(t *testing.T) {
		if res := run(Job{Code: `Test-Path C:\mark; "Brisbane café ✓"; exit 3`}); res.ExitCode != 3 || res.Output != "False\nBrisbane café ✓\n" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("starts every time", func(t *testing.T) {
		for range 12 {
			if res := run(Job{Code: `1`}); res.Output != "1\n" {
				t.Errorf("%+v", res)
			}
		}
	})
	t.Run("files", func(t *testing.T) {
		const session = "windows-0123456789"
		res := run(Job{Session: session, Files: []File{{"käse.csv", []byte("a,b\n1,2\n")}}, Code: `(Import-Csv 'käse.csv').b; New-Item -ItemType Directory sub | Out-Null; 'kept' > sub/note.txt; 'for you' > outputs/é.txt`})
		if res.Output != "2\n" || len(res.Files) != 1 || res.Files[0].Name != "outputs/é.txt" || !res.Kept || !res.Fresh {
			t.Errorf("%+v", res)
		}
		// N.txt and n.txt are one name to Windows, so one of them stays behind.
		two := []File{{"N.txt", []byte("big")}, {"n.txt", []byte("small")}}
		res = run(Job{Session: session, Files: two, Code: `Get-Content sub/note.txt, n.txt; Test-Path 'käse.csv'`})
		if !strings.HasPrefix(res.Output, "kept\nbig\nTrue\n") || !strings.Contains(res.Output, "names: n.txt. They're still here") || res.Fresh || len(res.Files) != 0 {
			t.Errorf("%+v", res)
		}
	})
	t.Run("internet", func(t *testing.T) {
		res := run(Job{Sites: []string{"www.powershellgallery.com", "cdn.powershellgallery.com", "devopsgallerystorage.blob.core.windows.net"}, Code: `Install-PSResource Microsoft.Graph.Authentication -TrustRepository
(Get-Command Connect-MgGraph).Name
powershell.exe -NoProfile -Command '(Invoke-WebRequest https://www.powershellgallery.com/api/v2/ -UseBasicParsing).StatusCode'
try { Invoke-WebRequest https://example.com } catch { 'not that one' }
foreach ($to in '1.1.1.1', '10.0.2.2', '172.17.0.1') { foreach ($port in 22, 80, 443, 3128) {
    $try = [Net.Sockets.TcpClient]::new()
    try { if ($try.ConnectAsync($to, $port).Wait(1000)) { "reached ${to}:$port" } } catch { }
} }`})
		if res.Output != "Connect-MgGraph\n200\nnot that one\n" || strings.Join(res.Refused, " ") != "example.com" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("domain", func(t *testing.T) {
		res := run(Job{System: WindowsDomain, Code: `(Get-ADDomain).DNSRoot
(Get-ADUser noah.taylor -Properties Department, Manager).Department
@(Get-ADGroupMember 'VPN users').Count
@(Get-ADUser -Filter 'Enabled -eq $false' -SearchBase 'OU=Staff,DC=hive,DC=test').Name
New-ADUser -Name 'Only Now' -SamAccountName only.now
(Get-ADUser only.now).Name
powershell.exe -NoProfile -Command "(Get-GPO 'Lock the screen').DisplayName; (New-GPO Mine).DisplayName; (Resolve-DnsName hive.test -Type SOA).PrimaryServer -like '*.hive.test'"
(Get-ADGroupMember 'Domain Admins').SamAccountName -contains $env:USERNAME
try { Invoke-WebRequest https://www.powershellgallery.com -TimeoutSec 10 } catch { 'no internet' }`})
		if res.ExitCode != 0 || res.Output != "hive.test\nIT\n4\nOliver Rossi\nOnly Now\nLock the screen\nMine\nTrue\nTrue\nno internet\n" {
			t.Errorf("%+v", res)
		}
		res = run(Job{System: WindowsDomain, Code: `@(Get-ADUser -Filter 'Name -eq "Only Now"').Count`})
		if res.Output != "0\n" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("stops in time", func(t *testing.T) {
		if res := run(Job{Seconds: 8, Code: `'started'; Start-Sleep 100`}); !res.TimedOut || res.Output != "started\n" {
			t.Errorf("%+v", res)
		}
	})
	t.Run("switched off by the code", func(t *testing.T) {
		if res := run(Job{Code: `Stop-Computer -Force; Start-Sleep 50`}); res.ExitCode == 0 || !strings.Contains(res.Output, "Windows stopped") {
			t.Errorf("%+v", res)
		}
	})
}
