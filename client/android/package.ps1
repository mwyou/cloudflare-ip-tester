param(
    [string]$Engine,
    [string]$Cfst,
    [Parameter(Mandatory=$true)][string]$OutputApk,
    [string]$Sdk = $(if ($env:ANDROID_HOME) { $env:ANDROID_HOME } else { "$env:LOCALAPPDATA\Android\Sdk" }),
    [string]$Jdk = $(if ($env:JAVA_HOME) { $env:JAVA_HOME } else { "C:\Program Files\Java\jdk-21" }),
    [string]$Keystore = "$env:USERPROFILE\.android\debug.keystore"
)
$ErrorActionPreference = "Stop"
function Run-Tool([string]$tool, [string[]]$arguments) {
    & $tool @arguments
    if ($LASTEXITCODE -ne 0) { throw "$tool failed ($LASTEXITCODE)" }
}
$workDir = (New-Item -ItemType Directory -Path (Join-Path ([IO.Path]::GetTempPath()) ("warp-apk-" + [guid]::NewGuid().ToString("N")))).FullName
if (!$Engine -or !$Cfst) {
    $previousTarget = @($env:GOOS, $env:GOARCH, $env:CGO_ENABLED)
    $clientDir = Split-Path -Parent $PSScriptRoot
    try {
        $env:GOOS = "android"
        $env:GOARCH = "arm64"
        $env:CGO_ENABLED = "0"
        if (!$Engine) {
            $Engine = Join-Path $workDir "libstudio.so"
            Run-Tool go @("-C",$clientDir,"build","-buildvcs=false","-trimpath","-ldflags=-s -w","-o",$Engine,".")
        }
        if (!$Cfst) {
            $Cfst = Join-Path $workDir "libcfst.so"
            Expand-Archive -LiteralPath (Join-Path $clientDir "third_party/cfst/source.zip") -DestinationPath $workDir
            Run-Tool go @("-C",(Join-Path $workDir "CloudflareSpeedTest-2.3.5"),"build","-trimpath","-ldflags=-s -w -X main.version=v2.3.5","-o",$Cfst,".")
        }
    } finally {
        $env:GOOS, $env:GOARCH, $env:CGO_ENABLED = $previousTarget
    }
}
$toolsDir = Join-Path $Sdk "build-tools\35.0.0"
$platform = Join-Path $Sdk "platforms\android-35\android.jar"
$classes = (New-Item -ItemType Directory -Path (Join-Path $workDir "classes")).FullName
$dexDir = (New-Item -ItemType Directory -Path (Join-Path $workDir "dex")).FullName
$base = Join-Path $workDir "base.apk"
Run-Tool (Join-Path $Jdk "bin\javac.exe") @("-encoding","UTF-8","--release","8","-classpath",$platform,"-d",$classes,(Join-Path $PSScriptRoot "MainActivity.java"))
$jar = Join-Path $workDir "app.jar"
Run-Tool (Join-Path $Jdk "bin\jar.exe") @("cf",$jar,"-C",$classes,".")
Run-Tool (Join-Path $toolsDir "d8.bat") @("--release","--min-api","26","--lib",$platform,"--output",$dexDir,$jar)
Run-Tool (Join-Path $toolsDir "aapt2.exe") @("link","-o",$base,"-I",$platform,"--manifest",(Join-Path $PSScriptRoot "AndroidManifest.xml"))
Add-Type -AssemblyName System.IO.Compression
Add-Type -AssemblyName System.IO.Compression.FileSystem
$archive = [IO.Compression.ZipFile]::Open($base,[IO.Compression.ZipArchiveMode]::Update)
try {
    [IO.Compression.ZipFileExtensions]::CreateEntryFromFile($archive,(Join-Path $dexDir "classes.dex"),"classes.dex") | Out-Null
    [IO.Compression.ZipFileExtensions]::CreateEntryFromFile($archive,$Engine,"lib/arm64-v8a/libstudio.so") | Out-Null
    [IO.Compression.ZipFileExtensions]::CreateEntryFromFile($archive,$Cfst,"lib/arm64-v8a/libcfst.so") | Out-Null
} finally { $archive.Dispose() }
$aligned = Join-Path $workDir "aligned.apk"
Run-Tool (Join-Path $toolsDir "zipalign.exe") @("-P","16","-f","4",$base,$aligned)
Run-Tool (Join-Path $toolsDir "apksigner.bat") @("sign","--ks",$Keystore,"--ks-key-alias","androiddebugkey","--ks-pass","pass:android","--key-pass","pass:android","--v4-signing-enabled","false","--out",$OutputApk,$aligned)
Run-Tool (Join-Path $toolsDir "apksigner.bat") @("verify","--verbose",$OutputApk)
