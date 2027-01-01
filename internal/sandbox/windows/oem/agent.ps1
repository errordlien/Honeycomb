# Starts with Windows. Takes one script over the serial port and runs it.
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'

for ($i = 0; -not $port; $i++) {
    try { $port = [IO.FileStream]::new('\\.\Global\net.hive.honeycomb', 'Open', 'ReadWrite', 'None', 1, $false) }
    catch { if ($i -gt 600) { throw }; Start-Sleep -Milliseconds 200 }
}

function Read-Bytes([int] $size) {
    $out = [byte[]]::new($size)
    $at = 0
    while ($at -lt $size) {
        $n = $port.Read($out, $at, [Math]::Min($size - $at, 65536))
        if ($n -eq 0) { Start-Sleep -Milliseconds 20 }
        $at += $n
    }
    , $out
}

function Read-Frame {
    $size = Read-Bytes 4
    [Array]::Reverse($size)
    , (Read-Bytes ([BitConverter]::ToInt32($size, 0)))
}

function Send-Frame([byte[]] $data) {
    $size = [BitConverter]::GetBytes([int]$data.Length)
    [Array]::Reverse($size)
    $port.Write($size, 0, 4)
    for ($at = 0; $at -lt $data.Length; $at += 32768) { $port.Write($data, $at, [Math]::Min(32768, $data.Length - $at)) }
    $port.Flush()
}

Send-Frame ([Text.Encoding]::UTF8.GetBytes('ready'))
$script = [scriptblock]::Create([Text.Encoding]::UTF8.GetString((Read-Frame)))
try { . $script }
catch { Send-Frame ([Text.Encoding]::UTF8.GetBytes((@{ broken = "$_ $($_.InvocationInfo.PositionMessage)" } | ConvertTo-Json -Compress))) }
