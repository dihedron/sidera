# Checks, on Windows, that a binary built here has the icon and the details that
# winres.sh gives it, as the properties of the file show them. CI runs it.
$ErrorActionPreference = 'Stop'
Set-Location (Join-Path $PSScriptRoot '..')

bash packaging/winres.sh 1.2.3-test
if ($LASTEXITCODE) { throw 'winres.sh failed' }
$name = (Select-String -Path Makefile -Pattern '^_APPLICATION_NAME *:?= *(\S+)').Matches[0].Groups[1].Value
go build -o "build/$name.exe" "./cmd/$name"
if ($LASTEXITCODE) { throw 'go build failed' }
$file = (Resolve-Path "build/$name.exe").Path

$info = [Diagnostics.FileVersionInfo]::GetVersionInfo($file)
$info | Format-List ProductName, OriginalFilename, ProductVersion, FileVersion, FileDescription, LegalCopyright
if ($info.ProductName -ne $name -or $info.OriginalFilename -ne "$name.exe") { throw 'wrong name' }
if ($info.ProductVersion -ne '1.2.3-test' -or $info.FileVersion -ne '1.2.3') { throw 'wrong version' }
if (-not $info.FileDescription -or $info.LegalCopyright -notlike '*Andrea*') { throw 'no description, or no copyright' }

# without an icon of its own, a program gets that of Windows, which has no navy star
Add-Type -AssemblyName System.Drawing
$icon = [Drawing.Icon]::ExtractAssociatedIcon($file).ToBitmap()
$navy = 0
foreach ($x in 0..($icon.Width - 1)) {
	foreach ($y in 0..($icon.Height - 1)) {
		$p = $icon.GetPixel($x, $y)
		if ($p.A -gt 200 -and $p.R -lt 60 -and $p.G -lt 80 -and $p.B -gt 80 -and $p.B -lt 140) { $navy++ }
	}
}
"$($icon.Width)x$($icon.Height), $navy navy pixels"
if ($navy -lt 100) { throw 'not the icon of sidera' }
