#Requires -RunAsAdministrator
<#
.SYNOPSIS
  beam M0: open TCP 53318 inbound for the local subnet only, and diagnose why it might still be blocked.

.DESCRIPTION
  - Shows each active network connection and its firewall profile (Public / Private / Domain).
  - Removes and re-creates ONE port-based allow rule (idempotent). Port-based, not program-based,
    because every 'go build' produces a new binary and program rules silently stop matching.
  - Finds inbound BLOCK rules that Windows created for m0probe / beam / go-build binaries when a
    "Windows Defender Firewall has blocked some features" prompt was cancelled. Block rules beat
    allow rules, so these silently defeat the rule this script adds.
  - Lists IPv4 addresses so you know which URL to open on the phone.

.EXAMPLE
  .\scripts\m0-firewall.ps1                # rule for the Private profile only (recommended at home)
  .\scripts\m0-firewall.ps1 -SetPrivate    # also mark the current internet connection as Private
  .\scripts\m0-firewall.ps1 -AllProfiles   # rule for Private and Public (e.g. a phone hotspot)
  .\scripts\m0-firewall.ps1 -RemoveBlocks  # also delete the stray block rules it finds
  .\scripts\m0-firewall.ps1 -Remove        # delete the beam rule again
#>
[CmdletBinding()]
param(
    [int]$Port = 53318,
    [switch]$SetPrivate,
    [switch]$AllProfiles,
    [switch]$RemoveBlocks,
    [switch]$Remove
)

$ErrorActionPreference = 'Stop'
$RuleName = "beam-dev-tcp-$Port"

if ($Remove) {
    $existing = Get-NetFirewallRule -DisplayName $RuleName -ErrorAction SilentlyContinue
    if ($existing) { $existing | Remove-NetFirewallRule; Write-Host "Removed rule '$RuleName'." }
    else { Write-Host "No rule named '$RuleName' exists." }
    return
}

# 1. Which profile is each active connection in? The rule only applies to the profiles it lists.
Write-Host "`n== Active connections ==" -ForegroundColor Cyan
$conns = @(Get-NetConnectionProfile)
$conns | Format-Table InterfaceAlias, Name, NetworkCategory, IPv4Connectivity -AutoSize | Out-Host

if ($SetPrivate) {
    # Only connections that actually reach the internet: avoids flipping WSL/Hyper-V/VPN adapters.
    foreach ($c in $conns | Where-Object { $_.IPv4Connectivity -eq 'Internet' -and $_.NetworkCategory -eq 'Public' }) {
        Set-NetConnectionProfile -InterfaceIndex $c.InterfaceIndex -NetworkCategory Private
        Write-Host "Set '$($c.InterfaceAlias)' ($($c.Name)) to Private." -ForegroundColor Yellow
    }
    $conns = @(Get-NetConnectionProfile)
}

$profiles = if ($AllProfiles) { @('Private', 'Public') } else { @('Private') }

$uncovered = $conns | Where-Object { $_.IPv4Connectivity -eq 'Internet' -and ($profiles -notcontains [string]$_.NetworkCategory) }
foreach ($c in $uncovered) {
    $msg = "'{0}' is in the {1} profile, which this rule will NOT cover. Re-run with -SetPrivate (trusted home network) or -AllProfiles." -f $c.InterfaceAlias, $c.NetworkCategory
    Write-Warning $msg
}

# 2. The allow rule. LocalSubnet = only addresses on the same subnet as the laptop, never the internet.
Get-NetFirewallRule -DisplayName $RuleName -ErrorAction SilentlyContinue | Remove-NetFirewallRule
New-NetFirewallRule -DisplayName $RuleName `
    -Description 'beam development: inbound HTTP from devices on the local subnet' `
    -Direction Inbound -Protocol TCP -LocalPort $Port -RemoteAddress LocalSubnet `
    -Action Allow -Profile $profiles | Out-Null
Write-Host ("`nAllow rule '{0}': TCP {1}, LocalSubnet only, profiles: {2}" -f $RuleName, $Port, ($profiles -join ', ')) -ForegroundColor Green

# 3. Stray block rules created by a cancelled firewall prompt. These take precedence over allow rules.
Write-Host "`n== Checking for inbound block rules on probe/beam binaries (takes a few seconds) ==" -ForegroundColor Cyan
$blocks = @(Get-NetFirewallRule -Direction Inbound -Action Block -Enabled True -ErrorAction SilentlyContinue |
    Where-Object { ($_ | Get-NetFirewallApplicationFilter).Program -match 'm0probe|beam|go-build' })
if ($blocks.Count -eq 0) {
    Write-Host "None found."
} elseif ($RemoveBlocks) {
    $blocks | ForEach-Object { Write-Host "Removing block rule: $($_.DisplayName)" -ForegroundColor Yellow; $_ | Remove-NetFirewallRule }
} else {
    $blocks | ForEach-Object { Write-Warning "Block rule overrides the allow rule: '$($_.DisplayName)'. Re-run with -RemoveBlocks." }
}

# 4. Candidate addresses for the phone.
Write-Host "`n== IPv4 addresses (use the Wi-Fi one) ==" -ForegroundColor Cyan
Get-NetIPAddress -AddressFamily IPv4 |
    Where-Object { $_.IPAddress -notlike '127.*' -and $_.IPAddress -notlike '169.254.*' } |
    ForEach-Object { "  http://{0}:{1}   [{2}]" -f $_.IPAddress, $Port, $_.InterfaceAlias } | Out-Host
