[CmdletBinding()]
param([switch] $Run)

Set-StrictMode -Version Latest
$ErrorActionPreference = 'Stop'
if (-not $Run -or $env:GITHUB_ACTIONS -ne 'true' -or $env:RUNNER_ENVIRONMENT -ne 'github-hosted' -or
    $env:RUNNER_OS -ne 'Windows' -or $env:RUNNER_ARCH -ne 'X64' -or -not $IsWindows) {
    throw 'Use PowerShell 7 and -Run on a disposable x64 Windows GitHub-hosted runner.'
}
if ([string]::IsNullOrWhiteSpace($env:RUNNER_TEMP) -or -not [IO.Path]::IsPathFullyQualified($env:RUNNER_TEMP)) {
    throw 'RUNNER_TEMP does not name an isolated local directory.'
}

function Invoke-Stage($Program, [string[]] $Arguments, $Stage, [int] $Seconds, $Directory = $runRoot) {
    $settings = [Diagnostics.ProcessStartInfo]::new()
    $settings.FileName = $Program
    $settings.WorkingDirectory = $Directory
    $settings.UseShellExecute = $false
    $settings.RedirectStandardOutput = $true
    $settings.RedirectStandardError = $true
    foreach ($argument in $Arguments) { $settings.ArgumentList.Add($argument) }
    foreach ($name in @($settings.Environment.Keys)) {
        if ($name -match '(TOKEN|SECRET|PASSWORD|CREDENTIAL|API.?KEY|AUTHORIZATION|^NPM_CONFIG_|^VORTEX_|^ELECTRON_|^NODE_OPTIONS$)') {
            [void] $settings.Environment.Remove($name)
        }
    }
    foreach ($name in @('HOME', 'USERPROFILE', 'APPDATA', 'LOCALAPPDATA')) {
        $settings.Environment[$name] = $testHome
    }

    $process = [Diagnostics.Process]::Start($settings)
    if ($null -eq $process) { throw "$Stage could not start." }
    try {
        $stdout = $process.StandardOutput.ReadToEndAsync()
        $stderr = $process.StandardError.ReadToEndAsync()
        if (-not $process.WaitForExit($Seconds * 1000)) {
            $process.Kill($true)
            [void] $process.WaitForExit(10000)
            throw "$Stage exceeded its $Seconds-second limit."
        }
        if (-not $stdout.Wait(5000) -or -not $stderr.Wait(5000)) {
            throw "$Stage completed without closing its output streams."
        }
        if ($Stage -eq 'Vortex manager proof' -and $stdout.Result.Length -ne 0) { Write-Output $stdout.Result.Trim() }
        if ($process.ExitCode -ne 0) {
            $details = $stderr.Result.Trim()
            throw "$Stage exited $($process.ExitCode). $($details.Substring(0, [Math]::Min(2400, $details.Length)))"
        }
    } finally {
        if (-not $process.HasExited) { $process.Kill($true) }
        $process.Dispose()
    }
}

$version = '2.12.0'
$hash = 'c8a6d6f426065945282cef67a75e714036becfcd7e862d70c29276b75c9d9bce'
$length = 383602560
$release = "https://github.com/Nexus-Mods/Vortex/releases/download/v$version/vortex-setup-$version.exe"
$runRoot = Join-Path $env:RUNNER_TEMP ('playersync-vortex-' + [Guid]::NewGuid().ToString('N'))
$testHome = Join-Path $runRoot 'home'
[void] (New-Item -ItemType Directory -Path $testHome -Force)
[void] (New-Item -ItemType Directory -Path (Join-Path $testHome 'Documents'), (Join-Path $testHome 'Desktop'))
Write-Output "Disposable Vortex test workspace: $runRoot"

try {
    $sevenZip = Get-Command '7z.exe' -ErrorAction SilentlyContinue
    $extractor = if ($null -ne $sevenZip) { $sevenZip.Source } else { Join-Path $env:ProgramFiles '7-Zip\7z.exe' }
    if (-not (Test-Path -LiteralPath $extractor -PathType Leaf)) { throw '7-Zip is required for installer-free Vortex extraction.' }
    $node = (Get-Command 'node.exe').Source
    $npm = Join-Path (Split-Path -Parent (Get-Command 'npm.cmd').Source) 'node_modules\npm\bin\npm-cli.js'
    if (-not (Test-Path -LiteralPath $npm -PathType Leaf)) { throw 'Use actions/setup-node to install Node.js and npm first.' }

    $installer = Join-Path $runRoot "vortex-setup-$version.exe"
    $curl = (Get-Command 'curl.exe').Source
    Invoke-Stage $curl @('--disable', '--fail', '--location', '--silent', '--show-error', '--proto', '=https',
        '--proto-redir', '=https', '--connect-timeout', '20', '--max-time', '215', '--max-filesize', "$length",
        '--output', $installer, $release) 'Pinned Vortex download' 230
    if ((Get-Item -LiteralPath $installer).Length -ne $length -or
        (Get-FileHash -LiteralPath $installer -Algorithm SHA256).Hash -ine $hash) {
        throw "Pinned Vortex $version release length or SHA-256 did not match."
    }
    Write-Output "Verified the pinned official Vortex $version release."

    $containerPath = Join-Path $runRoot 'installer-contents'
    Invoke-Stage $extractor @('x', '-y', "-o$containerPath", $installer) 'Vortex NSIS unpack' 100
    $archives = @(Get-ChildItem -LiteralPath $containerPath -Recurse -File -Filter 'app-64.7z')
    $appPath = $containerPath
    if ($archives.Count -eq 1) {
        $appPath = Join-Path $runRoot 'application'
        Invoke-Stage $extractor @('x', '-y', "-o$appPath", $archives[0].FullName) 'Vortex application unpack' 100
    } elseif ($archives.Count -gt 1) {
        throw 'The verified installer contained multiple x64 application payloads.'
    }
    $apps = @(Get-ChildItem -LiteralPath $appPath -Recurse -File -Filter 'Vortex.exe' |
        Where-Object { Test-Path -LiteralPath (Join-Path $_.DirectoryName 'resources\app.asar') -PathType Leaf })
    if ($apps.Count -ne 1) { throw 'Expected one extracted Vortex.exe with resources\app.asar.' }

    $nodeDeps = Join-Path $runRoot 'node-dependencies'
    [void] (New-Item -ItemType Directory -Path $nodeDeps)
    $npmSettings = Join-Path $nodeDeps 'empty.npmrc'
    [IO.File]::WriteAllText($npmSettings, '')
    [IO.File]::WriteAllText((Join-Path $nodeDeps 'package.json'), '{"name":"playersync-vortex-ci","version":"0.0.0","private":true}')
    Invoke-Stage $node @($npm, 'install', '--ignore-scripts', '--no-audit', '--no-fund', '--no-package-lock',
        '--save-exact', '--userconfig', $npmSettings, '--registry', 'https://registry.npmjs.org',
        'playwright@1.61.1') 'Pinned Playwright setup' 100 $nodeDeps
    $extension = Join-Path (Split-Path -Parent $PSScriptRoot) 'vortex-extension'
    $driver = Join-Path $PSScriptRoot 'windows_vortex_manager.cjs'
    $playwright = Join-Path $nodeDeps 'node_modules\playwright'
    Invoke-Stage $node @($driver, $runRoot, $apps[0].FullName, $extension, $playwright, $version) 'Vortex manager proof' 270
} finally {
    $prefix = $runRoot + [IO.Path]::DirectorySeparatorChar
    foreach ($process in @(Get-Process -Name 'Vortex' -ErrorAction SilentlyContinue)) {
        if ($process.Path -and $process.Path.StartsWith($prefix, [StringComparison]::OrdinalIgnoreCase)) {
            $process.Kill($true)
            [void] $process.WaitForExit(10000)
        }
    }
}
