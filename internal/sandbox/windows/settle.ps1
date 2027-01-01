# The first start after setup: says what's there, tidies up and switches off.
# build.py sends this to agent.ps1.
$licence = Get-CimInstance SoftwareLicensingProduct -Filter 'PartialProductKey IS NOT NULL' |
    Where-Object ApplicationID -eq '55c92734-d682-4d71-983e-d6ec3f16059f' | Select-Object -First 1
$about = @{
    windows = (Get-CimInstance Win32_OperatingSystem).Caption
    version = [Environment]::OSVersion.Version.ToString()
    powershell = $PSVersionTable.PSVersion.ToString()
    licensed = $licence.LicenseStatus -eq 1
    minutes = [long]$licence.GracePeriodRemaining
    modules = @(Get-Module -ListAvailable -SkipEditionCheck | ForEach-Object Name | Sort-Object -Unique)
}
Remove-Item -Recurse -Force C:\OEM, C:\Windows\Temp\*, C:\Windows\SoftwareDistribution\Download\* -ErrorAction Ignore
Send-Frame ([Text.Encoding]::UTF8.GetBytes(($about | ConvertTo-Json -Compress)))
Start-Sleep 20  # Windows still has things to do after its first start
Stop-Computer -Force
