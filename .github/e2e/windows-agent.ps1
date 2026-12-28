# Installs the agent built in this job with deploy/agent/install.ps1, in
# Windows PowerShell 5.1 as a person would, and looks at what is left behind:
# the service, its account, its privilege and who may read and write its files.
# The hub does not exist: the agent keeps trying to connect.
param([Parameter(Mandatory = $true)][string]$Binary)
$ErrorActionPreference = 'Stop'
$script = Join-Path $PSScriptRoot '..\..\deploy\agent\install.ps1'
$dir = Join-Path $env:ProgramFiles 'Farranest'
$data = Join-Path $dir 'data'
$account = 'NT SERVICE\farranest-agent'

function Check([bool]$ok, [string]$what) {
  if (-not $ok) { throw "FAILED: $what" }
  Write-Host "ok: $what"
}
# As the command of Add machine runs it: the text of the script, not a file.
function Install([hashtable]$options) {
  & ([scriptblock]::Create((Get-Content -Raw -LiteralPath $script))) @options
}
function Rejected([hashtable]$options, [string]$why) {
  $said = ''
  try { Install $options 6>$null } catch { $said = "$_" }
  Check ($said -like "*$why*") "refused: $why"
}
# Who else, besides those named, has any permission on a path.
function Others([string]$path, [string[]]$known) {
  @((Get-Acl -LiteralPath $path).Access | ForEach-Object { $_.IdentityReference.Value } | Where-Object { $known -notcontains $_ })
}

$hash = (Get-FileHash -Algorithm SHA256 -LiteralPath $Binary).Hash.ToLower()
$first = @{ Hub = 'https://farranest.example.com'; HubKey = 'ed25519:AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA='; Token = 'example'; Name = "PC: Sam's"; Binary = $Binary; Sha256 = $hash }

Rejected @{ Binary = $Binary } '-Hub is missing'
Rejected @{ Binary = $Binary; Hub = $first.Hub } '-HubKey is missing'
$wrong = $first.Clone(); $wrong.Sha256 = '0' * 64
Rejected $wrong 'nothing was installed'
Check (-not (Get-Service farranest-agent -ErrorAction SilentlyContinue)) 'a wrong hash leaves no service'
Check (@(Get-ChildItem -LiteralPath $dir).Count -eq 0) 'a wrong hash leaves no file'

Install $first
Start-Sleep -Seconds 5
$svc = Get-CimInstance Win32_Service -Filter "Name='farranest-agent'"
Check ($svc.State -eq 'Running') 'the service runs'
Check ($svc.StartMode -eq 'Auto') 'it starts with Windows'
Check ($svc.StartName -eq $account) "it runs as $account"
$privs = @(sc.exe qprivs farranest-agent | Select-String -AllMatches 'Se\w+Privilege' | ForEach-Object { $_.Matches.Value })
Check (($privs -join ',') -eq 'SeChangeNotifyPrivilege') "its only privilege is SeChangeNotifyPrivilege ($privs)"

$admins = 'NT AUTHORITY\SYSTEM', 'BUILTIN\Administrators'
Check ((Others $data ($admins + $account)).Count -eq 0) 'nobody else reads its folder'
Check ((Others "$data\agent.yml" ($admins + $account)).Count -eq 0) 'nobody else reads agent.yml'
$write = [Security.AccessControl.FileSystemRights]'WriteData, AppendData, Delete, ChangePermissions, TakeOwnership'
foreach ($p in $dir, "$dir\farranest-agent.exe", $data, "$data\agent.yml") {
  $can = @((Get-Acl -LiteralPath $p).Access | Where-Object {
      $_.AccessControlType -eq 'Allow' -and ($_.FileSystemRights -band $write) -and
      ($_.IdentityReference.Value -eq $account -or $_.IdentityReference.Value -like '*\Users' -or $_.IdentityReference.Value -like '*Everyone')
    })
  Check ($can.Count -eq 0) "neither the service nor a user writes in $p"
}
$yml = Get-Content -Raw -LiteralPath "$data\agent.yml"
Check ($yml -like "*name: 'PC: Sam''s'*" -and $yml -like '*power: auto*') 'agent.yml has what the command said'
$log = @(Get-WinEvent -ProviderName farranest-agent -MaxEvents 20 | ForEach-Object { $_.Message })
Check (@($log -like '*no connection to the hub*').Count -gt 0) 'the service writes to the event log'

# The same command again: an update.
$identity = (Get-FileHash -LiteralPath "$data\state\identity.json").Hash
$before = $svc.ProcessId
Install @{ Binary = $Binary; Sha256 = $hash }
$svc = Get-CimInstance Win32_Service -Filter "Name='farranest-agent'"
Check ($svc.State -eq 'Running' -and $svc.ProcessId -ne $before) 'an update starts the service again'
Check ((Get-Content -Raw -LiteralPath "$data\agent.yml") -ceq $yml) 'an update keeps agent.yml'
Check ((Get-FileHash -LiteralPath "$data\state\identity.json").Hash -eq $identity) 'an update keeps the identity'

# What someone who controls the service can do with the only folder it writes
# in: put a link there, to the program's folder, and wait for an update. The
# machine's private key was then written there, where every user reads it.
$state = "$data\state"
foreach ($link in $state, "$state\deep\link") {
  Stop-Service farranest-agent
  Get-Process farranest-agent -ErrorAction SilentlyContinue | Wait-Process -Timeout 30
  if ($link -eq $state) { Move-Item -LiteralPath $state -Destination "$env:TEMP\state" }
  else { New-Item -ItemType Directory -Path "$state\deep" | Out-Null }
  New-Item -ItemType Junction -Path $link -Value $dir | Out-Null
  # The real agent cannot start without its identity, which the first link hides.
  if ($link -ne $state) { Start-Service farranest-agent }
  Rejected @{ Binary = $Binary; Sha256 = $hash } "found a link where the agent keeps its files: $link"
  Check (-not (Test-Path -LiteralPath "$dir\identity.json")) 'nothing is written through the link'
  Check ((Get-Service farranest-agent).Status -eq 'Stopped') 'and leaves the service stopped'
  [IO.Directory]::Delete($link)   # the link alone
  if ($link -eq $state) { Move-Item -LiteralPath "$env:TEMP\state" -Destination $state }
  else { Remove-Item -LiteralPath "$state\deep" }
  Install @{ Binary = $Binary; Sha256 = $hash }
  Check ((Get-Service farranest-agent).Status -eq 'Running') 'without the link it updates'
}

# An update that fails halfway: with a program in place that is no agent, and
# with the old one impossible to move.
function StillThere([string]$what) {
  Check ((Get-Service farranest-agent).Status -eq 'Running') "$what leaves the service running"
  Check ((Get-FileHash -Algorithm SHA256 -LiteralPath "$dir\farranest-agent.exe").Hash -eq $hash) "$what leaves the previous agent"
  Check (@(Get-ChildItem -LiteralPath $dir -Filter *.exe).Count -eq 1) "$what leaves no other program"
}
Rejected @{ Binary = "$env:SystemRoot\System32\where.exe" } 'the previous agent is running again'
StillThere 'an update to a program that fails'
$held = [IO.File]::Open("$dir\farranest-agent.exe", 'Open', 'Read', 'Read')
try { Rejected @{ Binary = $Binary; Sha256 = $hash } 'the previous agent is running again' } finally { $held.Close() }
StillThere 'an update that cannot move the agent'

# What the docs say to remove it, with a link to a folder that is not the agent's.
$other = Join-Path $env:TEMP 'other'
New-Item -ItemType Directory -Path $other | Out-Null
Set-Content -LiteralPath "$other\keep.txt" -Value 'keep'
New-Item -ItemType Junction -Path "$state\link" -Value $other | Out-Null
& "$dir\farranest-agent.exe" uninstall
Check ($LASTEXITCODE -eq 0) 'uninstall'
Get-Process farranest-agent -ErrorAction SilentlyContinue | Wait-Process -Timeout 30
Check (-not (Get-Service farranest-agent -ErrorAction SilentlyContinue)) 'no service is left'
Remove-Item -Recurse "$dir"
Check (-not (Test-Path -LiteralPath $dir)) 'no file is left'
Check (Test-Path -LiteralPath "$other\keep.txt") 'removing it does not follow a link'
