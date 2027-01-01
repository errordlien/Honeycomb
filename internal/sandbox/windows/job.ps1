# Runs one piece of code. agent.ps1 gets this from vm.py, with its functions.
$job = [Text.Encoding]::UTF8.GetString((Read-Frame)) | ConvertFrom-Json
$folder = Read-Frame
$work = 'C:\work'
$run = 'C:\run'
$null = New-Item -ItemType Directory -Force $work, $run

# Whether some files didn't make it here or back. The ones vm.py has stay, then.
$left = $false
$unpack = [Formats.Tar.TarReader]::new([IO.Compression.GZipStream]::new([IO.MemoryStream]::new($folder), [IO.Compression.CompressionMode]::Decompress))
while ($entry = $unpack.GetNextEntry()) {
    $path = Join-Path $work $entry.Name
    try {
        if ($entry.EntryType -eq 'Directory') { $null = New-Item -ItemType Directory -Force $path }
        else {
            $null = [IO.Directory]::CreateDirectory([IO.Path]::GetDirectoryName($path))
            $entry.ExtractToFile($path, $true)
        }
    } catch { $left = $true }  # vm.py leaves out names that Windows doesn't allow
}
# With a mark in front, so Windows PowerShell reads it as UTF-8 too.
[IO.File]::WriteAllText("$run\code.ps1", $job.code, [Text.UTF8Encoding]::new($true))

if ($job.online) {
    $proxy = '10.0.2.100:3128'
    for ($i = 0; $i -lt 60; $i++) {
        $try = [Net.Sockets.TcpClient]::new()
        try { if ($try.ConnectAsync('10.0.2.100', 3128).Wait(500)) { break } } catch { Start-Sleep -Milliseconds 250 } finally { $try.Dispose() }
    }
    foreach ($name in 'HTTP_PROXY', 'HTTPS_PROXY', 'ALL_PROXY') { Set-Item "env:$name" "http://$proxy" }
    $env:NO_PROXY = 'localhost,127.0.0.1'
    # Windows PowerShell and much of Windows look here instead.
    $settings = 'HKCU:\Software\Microsoft\Windows\CurrentVersion\Internet Settings'
    Set-ItemProperty $settings ProxyServer $proxy
    Set-ItemProperty $settings ProxyEnable 1
    foreach ($net in 'Framework', 'Framework64') {
        $path = "$env:windir\Microsoft.NET\$net\v4.0.30319\Config\machine.config"
        $config = [xml]::new()
        $config.Load($path)
        $part = $config.DocumentElement['system.net'] ?? $config.DocumentElement.AppendChild($config.CreateElement('system.net'))
        $part.InnerXml = "<defaultProxy><proxy usesystemdefault=`"False`" proxyaddress=`"http://$proxy`" bypassonlocal=`"True`"/></defaultProxy>"
        $config.Save($path)
    }
    $null = netsh.exe winhttp set proxy $proxy
}

$start = [Diagnostics.ProcessStartInfo]::new('cmd.exe', "/d /s /c `"chcp 65001 >nul & `"$PSHOME\pwsh.exe`" -NoLogo -NoProfile -NonInteractive -ExecutionPolicy Bypass -File $run\code.ps1 <nul >$run\out.txt 2>&1`"")
$start.WorkingDirectory = $work
$start.UseShellExecute = $false
$start.CreateNoWindow = $true
$clock = [Diagnostics.Stopwatch]::StartNew()
$code = [Diagnostics.Process]::Start($start)
$late = -not $code.WaitForExit([int]$job.seconds * 1000)
if ($late) {
    $null = taskkill.exe /T /F /PID $code.Id 2>&1
    $null = $code.WaitForExit(10000)
}
$took = $clock.Elapsed.TotalSeconds

# The start and the end, if it's a lot.
$most = 50000
$said = ''
try {
    $out = [IO.File]::Open("$run\out.txt", 'Open', 'Read', 'ReadWrite, Delete')
    $part = [byte[]]::new($most)
    $size = $out.Length
    $said = [Text.Encoding]::UTF8.GetString($part, 0, $out.Read($part, 0, $most))
    if ($size -gt $most) {
        $rest = [Math]::Min($size - $most, $most)
        if ($size - $most - $rest -gt 0) { $said += "`n[$($size - $most - $rest) bytes left out]`n" }
        $null = $out.Seek(-$rest, 'End')
        $said += [Text.Encoding]::UTF8.GetString($part, 0, $out.Read($part, 0, $rest))
    }
    $out.Dispose()
} catch { $said = "[What it printed couldn't be read: $_]" }

$back = [IO.MemoryStream]::new()
$zip = [IO.Compression.GZipStream]::new($back, [IO.Compression.CompressionLevel]::Fastest, $true)
$any = $false
$pack = [Formats.Tar.TarWriter]::new($zip, $true)
foreach ($one in Get-ChildItem $work -Recurse -Force -Attributes !ReparsePoint -ErrorAction Ignore) {
    if ($back.Length -gt 100MB) { $left = $true; break }
    try { $pack.WriteEntry($one.FullName, $one.FullName.Substring($work.Length + 1).Replace('\', '/')); $any = $true }
    catch { $left = $true }  # still in use
}
$pack.Dispose()
$zip.Dispose()

Send-Frame ([Text.Encoding]::UTF8.GetBytes((@{
    exitCode = $(if ($late -or -not $code.HasExited) { 1 } else { $code.ExitCode })
    late = $late; seconds = [Math]::Round($took, 1); output = $said; left = $left
} | ConvertTo-Json -Compress)))
Send-Frame $(if ($any) { $back.ToArray() } else { [byte[]]::new(0) })
