# Installs farranest-agent as a Windows service, or updates it.
#
# Usage (this is the command Farranest gives under Machines -> Add machine),
# in PowerShell as administrator:
#   & ([scriptblock]::Create((irm https://farranest.home.arpa/api/v1/agent/install.ps1))) -Hub https://farranest.home.arpa -HubKey ed25519:... -Token ...
#
# Options:
#   -Hub URL        Farranest address (required the first time)
#   -HubKey KEY     hub key ("ed25519:...") to pin it from the start (required the first time)
#   -Token TOKEN    one-time sign-up token (without it the machine waits for approval)
#   -Name NAME      name Farranest will show (default: the computer's name)
#   -Binary PATH    farranest-agent.exe already downloaded
#   -Version VER    release to download (v1.2.3); default: the latest release
#   -Sha256 HEX     SHA-256 the binary must have. The command Farranest gives has it.
#   -FromHub        download the binary from -Hub instead of the GitHub release
#
# Without -Binary it downloads the agent and checksums.txt from the GitHub
# release and checks the SHA-256 (with -FromHub, from -Hub instead, and only
# -Sha256 checks it). It touches nothing outside %ProgramFiles%\Farranest, the
# farranest-agent service and its source in the Application event log.
#
# ASCII only: Windows PowerShell reads a file without a BOM in the local code page.
param(
  [string]$Hub = '',
  [string]$HubKey = '',
  [string]$Token = '',
  [string]$Name = '',
  [string]$Binary = '',
  [string]$Version = 'latest',
  [string]$Sha256 = '',
  [switch]$FromHub
)
$ErrorActionPreference = 'Stop'
$ProgressPreference = 'SilentlyContinue'   # the progress bar makes 5.1 download many times slower
$repo = 'farravid/farranest'
$svc = 'farranest-agent'
$file = 'farranest-agent-windows-amd64.exe'

function Fail([string]$msg) { throw "farranest-agent: $msg" }
# By full path: this runs as administrator, and PATH may hold folders others can write to.
function Run([string]$exe) {
  & $exe @args | Out-Null
  if ($LASTEXITCODE -ne 0) { Fail "$exe failed ($LASTEXITCODE)" }
}
function Download([string]$url, [string]$to) {
  Write-Host "Downloading $url"
  Invoke-WebRequest -UseBasicParsing -Uri $url -OutFile $to
}
# YAML value in single quotes: a name like "PC: living room" does not break agent.yml.
function Quote([string]$v) { "'" + ($v -replace "'", "''") + "'" }
# The links (junctions, symbolic links) in a folder, itself included. The
# attributes come from the listing, and a folder that can't be listed is an error.
function Links([IO.DirectoryInfo]$folder) {
  if (-not $folder.Exists) { return }
  if ($folder.Attributes -band [IO.FileAttributes]::ReparsePoint) { return $folder.FullName }
  foreach ($i in $folder.GetFileSystemInfos()) {
    if ($i.Attributes -band [IO.FileAttributes]::ReparsePoint) { $i.FullName }
    elseif ($i -is [IO.DirectoryInfo]) { Links $i }
  }
}

$me = [Security.Principal.WindowsPrincipal][Security.Principal.WindowsIdentity]::GetCurrent()
if (-not $me.IsInRole([Security.Principal.WindowsBuiltInRole]::Administrator)) { Fail 'run it in PowerShell as administrator' }
$arch = $env:PROCESSOR_ARCHITECTURE
if ($env:PROCESSOR_ARCHITEW6432) { $arch = $env:PROCESSOR_ARCHITEW6432 }
if ($arch -ne 'AMD64') { Fail "unsupported architecture: $arch" }
if ($PSBoundParameters.ContainsKey('Sha256') -and $Sha256 -notmatch '^[0-9a-fA-F]{64}$') { Fail '-Sha256 is not a SHA-256: copy the whole command again' }

$programs = $env:ProgramFiles
if ($env:ProgramW6432) { $programs = $env:ProgramW6432 }   # a 32-bit PowerShell
$dir = Join-Path $programs 'Farranest'
$exe = Join-Path $dir 'farranest-agent.exe'
$old = Join-Path $dir 'previous.exe'
$data = Join-Path $dir 'data'
$state = Join-Path $data 'state'
$cfg = Join-Path $data 'agent.yml'
$icacls = Join-Path $env:SystemRoot 'System32\icacls.exe'

if (-not (Test-Path -LiteralPath $cfg)) {
  # Without a pinned key the agent would trust whatever answers at -Hub the first time.
  if (-not $Hub) { Fail '-Hub is missing' }
  if (-not $HubKey) { Fail '-HubKey is missing: copy the whole command from Machines -> Add machine' }
}
if ($FromHub -and -not $Hub) { Fail '-FromHub needs -Hub' }
if ($Hub -and $Hub -notmatch '^https?://') { Fail '-Hub must start with https://' }
if ($Hub -match '^http://') {
  if ($Sha256) {
    Write-Warning '-Hub without https://. -Sha256 protects the binary only if this script and the command reached you by a trusted route, not over http://.'
  } else {
    Write-Warning '-Hub without https://: the binary may arrive unencrypted and anyone on the network could change it. Use it only for tests.'
  }
}
$Hub = $Hub.TrimEnd('/')
# An old .NET default without TLS 1.2; 0 leaves the choice to Windows.
$tls = [Net.ServicePointManager]::SecurityProtocol
if ([int]$tls -ne 0) { [Net.ServicePointManager]::SecurityProtocol = $tls -bor [Net.SecurityProtocolType]::Tls12 }

# In Program Files and not in %TEMP%: programs of this same user that are not
# administrators can write there, and could change the file after the check.
New-Item -ItemType Directory -Force -Path $dir | Out-Null
$new = Join-Path $dir ('new-' + [guid]::NewGuid().ToString('N') + '.exe')
$sums = "$new.txt"
try {
  $what = 'the agent downloaded'
  if ($Binary) {
    $what = $Binary
    Copy-Item -LiteralPath $Binary -Destination $new
  } elseif ($FromHub) {
    Download "$Hub/api/v1/agent/download/windows-amd64" $new
  } else {
    if ($Version -eq 'latest') { $base = "https://github.com/$repo/releases/latest/download" }
    else { $base = "https://github.com/$repo/releases/download/v" + $Version.TrimStart('v') }
    Download "$base/$file" $new
    Download "$base/checksums.txt" $sums
    # checksums.txt is signed with cosign (keyless); the docs explain how to verify it (add-machines).
    $line = @(Get-Content -LiteralPath $sums | Where-Object { $_ -match ('^[0-9a-f]{64}  ' + [regex]::Escape($file) + '$') })
    if ($line.Count -ne 1 -or (Get-FileHash -Algorithm SHA256 -LiteralPath $new).Hash -ne $line[0].Substring(0, 64)) {
      Fail "SHA-256 of $file does not match checksums.txt; nothing was installed"
    }
  }
  # The hash came with the command, not with the download.
  if ($Sha256 -and (Get-FileHash -Algorithm SHA256 -LiteralPath $new).Hash -ne $Sha256) {
    Fail ("$what is not the agent this command was made for; nothing was installed.`n" +
      "If Farranest was updated after you copied the command, copy a new one from Machines -> Add machine.`n" +
      "If it was not, the file may have been tampered with: do not install it, and report it (https://github.com/$repo/security).")
  }

  $was = Get-Service -Name $svc -ErrorAction SilentlyContinue
  $running = $was -and $was.Status -eq 'Running'
  $restart = $running
  $kept = $false
  try {
    if ($was) {
      Stop-Service -Name $svc
      # A stopped service still holds its .exe until the process ends.
      Get-Process -Name $svc -ErrorAction SilentlyContinue | Wait-Process -Timeout 30
    }

    # The service writes in $state. A link there would take the files below,
    # written as administrator, wherever it points: the machine's private key
    # to a folder every user reads. The agent never makes one, so the service
    # then stays stopped.
    $restart = $false
    $links = @(Links $data)
    if ($links.Count -gt 0) {
      Fail ("found a link where the agent keeps its files: $($links -join ', ')`n" +
        "The agent never makes one, so another program may have made it through the agent. Nothing was changed.`n" +
        'Find out where it came from. To go on, delete the link, not what it points to, and run this again.')
    }
    $restart = $running

    if (Test-Path -LiteralPath $exe) {
      Move-Item -Force -LiteralPath $exe -Destination $old
      $kept = $true
    }
    Move-Item -Force -LiteralPath $new -Destination $exe
    # A file moved keeps its permissions, and one copied from elsewhere may bring its own.
    Run $icacls $exe /reset

    Run $exe install

    # The token and the identity are in $data. By SID, because the groups' names
    # change with the language of Windows. The service's account reads the
    # configuration and writes only in $state.
    $account = (New-Object Security.Principal.NTAccount "NT SERVICE\$svc").Translate([Security.Principal.SecurityIdentifier]).Value
    New-Item -ItemType Directory -Force -Path $data | Out-Null
    Run $icacls $data /inheritance:r /grant:r '*S-1-5-18:(OI)(CI)F' '*S-1-5-32-544:(OI)(CI)F' "*${account}:(OI)(CI)RX"
    New-Item -ItemType Directory -Force -Path $state | Out-Null
    Run $icacls $state /grant:r "*${account}:(OI)(CI)M"

    if (Test-Path -LiteralPath $cfg) {
      Write-Host "$cfg already exists: left as it is"
    } else {
      $lines = @('# Generated by install.ps1. Reference: deploy/agent/agent.example.yml', "hub: $(Quote $Hub)", "hubKey: $(Quote $HubKey)")
      if ($Token) { $lines += "token: $(Quote $Token)" }
      if ($Name) { $lines += "name: $(Quote $Name)" }
      # auto: a desktop or a laptop is off now and then, and that is no failure.
      $lines += 'power: auto'
      [IO.File]::WriteAllLines($cfg, [string[]]$lines)   # UTF-8 without a BOM
    }

    # Before the service starts, or both would create the identity at once.
    $known = Test-Path -LiteralPath (Join-Path $state 'identity.json')
    $fingerprint = & $exe fingerprint
    if ($LASTEXITCODE -ne 0) { Fail "could not read $cfg or create the identity in $state" }
    Start-Service -Name $svc
  } catch {
    $why = "$_"
    $left = ''
    if ($was) { $left = "`nThe farranest-agent service is stopped." }
    try {
      if ($kept) {
        Stop-Service -Name $svc -ErrorAction SilentlyContinue
        Get-Process -Name $svc -ErrorAction SilentlyContinue | Wait-Process -Timeout 30
        Move-Item -Force -LiteralPath $old -Destination $exe
      }
      if ($restart) {
        Start-Service -Name $svc
        $left = "`nThe update was not made: the previous agent is running again."
      }
    } catch {
      $left = "`nThe previous agent could not be started again ($_). The farranest-agent service is stopped."
      if (Test-Path -LiteralPath $old) { $left += " The previous program is $old." }
    }
    throw "$why$left"
  }
  Remove-Item -Force -ErrorAction SilentlyContinue -LiteralPath $old
} finally {
  Remove-Item -Force -ErrorAction SilentlyContinue -LiteralPath $new, $sums
}

Write-Host ''
Write-Host 'farranest-agent installed. Fingerprint of this machine:'
Write-Host $fingerprint
if ($known) {
  Write-Host "This machine keeps its identity. If Farranest doesn't show it yet, approve it there after checking that the fingerprint matches."
  Write-Host "If it was removed from Farranest, stop the service, delete $data and run this again with a new token."
} elseif (-not $Token) {
  Write-Host 'No sign-up token: approve the machine in Farranest after checking that the fingerprint matches.'
}
