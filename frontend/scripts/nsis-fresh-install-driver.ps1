# Drives the NSIS wizard of a FIRST install of a TEST-SCOPED installer, including the Memories
# folder page. Called by nsis-memories-harness.mjs.
#
#   powershell -File nsis-fresh-install-driver.ps1 -InstallerPid <pid> -InstallerDir <dir> -LabRoot <dir>
#        -InstallDir <dir under LabRoot> -MemoriesDir <dir under LabRoot> -Identity <id> -OutFile <transcript.json>
#
# Safety rules (the script exits without clicking anything when one fails):
#   * the installer's executable must be in -InstallerDir and be named for the test identity;
#   * "Only for me" must already be selected (all users needs elevation and writes machine-wide);
#   * the install folder and the Memories folder it types must both be under -LabRoot;
#   * it clicks only Next / Install / Finish, and clears "Run ..." so the app is not started.
param(
	[Parameter(Mandatory = $true)][int]$InstallerPid,
	[Parameter(Mandatory = $true)][string]$InstallerDir,
	[Parameter(Mandatory = $true)][string]$LabRoot,
	[Parameter(Mandatory = $true)][string]$InstallDir,
	[Parameter(Mandatory = $true)][string]$MemoriesDir,
	[Parameter(Mandatory = $true)][string]$Identity,
	[Parameter(Mandatory = $true)][string]$OutFile
)
Add-Type -AssemblyName UIAutomationClient
Add-Type -AssemblyName UIAutomationTypes
Add-Type @"
using System; using System.Runtime.InteropServices;
public static class NsisF {
  [DllImport("user32.dll")] public static extern IntPtr SendMessage(IntPtr h, int m, IntPtr w, IntPtr l);
  [DllImport("user32.dll", CharSet = CharSet.Unicode)] public static extern IntPtr SendMessage(IntPtr h, int m, IntPtr w, string l);
  [DllImport("user32.dll")] public static extern bool PostMessage(IntPtr h, int m, IntPtr w, IntPtr l);
}
"@
$transcript = New-Object System.Collections.ArrayList
function Save($status) { [pscustomobject]@{ status = $status; transcript = $transcript } | ConvertTo-Json -Depth 6 | Set-Content -LiteralPath $OutFile -Encoding utf8 }
# Written after every step, so a stalled run shows where it stopped.
function Note($msg, $data) { [void]$transcript.Add([pscustomobject]@{ t = (Get-Date).ToString('o'); note = $msg; data = $data }); Save 'running' }
function Under($child, $parent) { return $child.ToLower().StartsWith($parent.TrimEnd('\').ToLower() + '\') }

$proc = Get-CimInstance Win32_Process -Filter "ProcessId=$InstallerPid"
if (-not $proc -or -not $proc.ExecutablePath -or -not (Under $proc.ExecutablePath $InstallerDir) -or ($proc.Name -notlike "AO Update Test $Identity Setup *")) {
	Note 'refused: not the test installer' $proc.ExecutablePath; Save 'refused'; exit 3
}
if (-not (Under $InstallDir $LabRoot) -or -not (Under $MemoriesDir $LabRoot)) { Note 'refused: a target folder is outside the lab root' $null; Save 'refused'; exit 3 }
Note 'installer verified' $proc.ExecutablePath

$root = [System.Windows.Automation.AutomationElement]::RootElement
function Get-Win {
	$c = New-Object System.Windows.Automation.PropertyCondition([System.Windows.Automation.AutomationElement]::ProcessIdProperty, $InstallerPid)
	return $root.FindFirst([System.Windows.Automation.TreeScope]::Children, $c)
}
function All($win) { return $win.FindAll([System.Windows.Automation.TreeScope]::Descendants, [System.Windows.Automation.Condition]::TrueCondition) }
function Texts($win) { return (All $win | ForEach-Object { $_.Current.Name } | Where-Object { $_ -ne '' }) -join ' || ' }
function Find-ById($win, $id) {
	return $win.FindFirst([System.Windows.Automation.TreeScope]::Descendants, (New-Object System.Windows.Automation.PropertyCondition([System.Windows.Automation.AutomationElement]::AutomationIdProperty, [string]$id)))
}
function Edits($win) { return @(All $win | Where-Object { $_.Current.ClassName -eq 'Edit' -and $_.Current.IsEnabled }) }
function Checked($el) { return [NsisF]::SendMessage([IntPtr]$el.Current.NativeWindowHandle, 0x00F0, [IntPtr]::Zero, [IntPtr]::Zero).ToInt32() }
# Presses a wizard button by posting WM_COMMAND with its id to the dialog. Posted, not sent: leaving
# a page into a custom page runs that page's own message loop inside the click, so a synchronous
# message would not return until the custom page was left. WM_COMMAND, not BM_CLICK: BM_CLICK is
# ignored when the dialog is not the active window, which it is not when driven in the background.
function Press($win, $id) {
	$button = Find-ById $win $id
	if (-not $button) { return $false }
	return [NsisF]::PostMessage([IntPtr]$win.Current.NativeWindowHandle, 0x0111, [IntPtr]$id, [IntPtr]$button.Current.NativeWindowHandle)
}
function SetText($el, $text) { [void][NsisF]::SendMessage([IntPtr]$el.Current.NativeWindowHandle, 0x000C, [IntPtr]::Zero, [string]$text) }
function GetText($el) { try { return $el.GetCurrentPattern([System.Windows.Automation.ValuePattern]::Pattern).Current.Value } catch { return $el.Current.Name } }

$deadline = (Get-Date).AddMinutes(8)
$seen = @{}
while ((Get-Date) -lt $deadline) {
	if (-not (Get-Process -Id $InstallerPid -ErrorAction SilentlyContinue)) { Note 'installer process exited' $null; Save 'exited'; exit 0 }
	$win = Get-Win
	if (-not $win) { Start-Sleep -Milliseconds 500; continue }
	$joined = Texts $win
	$page = if ($joined -match 'Who should this application be installed for') { 'install-for' }
		elseif ($joined -match 'Choose Memories Folder') { 'memories' }
		elseif ($joined -match 'Choose Install Location|Destination Folder') { 'directory' }
		elseif ($joined -match 'Completing|has been installed on your computer') { 'finish' }
		elseif ($joined -match 'Installing|Please wait while') { 'installing' }
		else { 'unknown' }
	if (-not $seen.ContainsKey($page)) { $seen[$page] = 0; Note "page: $page" $joined }
	$seen[$page]++
	if ($seen[$page] -gt 1 -and $page -ne 'finish') {
		# A page that was acted on and is still showing after 20 s did not take the action.
		if ($page -in 'install-for','directory','memories' -and $seen[$page] -gt 30) { Note "stalled on page: $page" $joined; Save 'stalled'; exit 6 }
		Start-Sleep -Milliseconds 600; continue
	}
	switch ($page) {
		'install-for' {
			$me = Find-ById $win 1202; $all = Find-ById $win 1201
			if ((Checked $me) -ne 1 -or (Checked $all) -ne 0) { Note 'refused: all-users would be installed' $null; Save 'refused'; exit 4 }
			[void](Press $win 1); Note 'clicked Next (only for me)' $null
		}
		'directory' {
			$edit = Find-ById $win 1019
			if (-not $edit) { Note 'refused: no install folder field' $null; Save 'refused'; exit 4 }
			SetText $edit $InstallDir
			Start-Sleep -Milliseconds 300
			$now = GetText $edit
			if ($now -ne $InstallDir) { Note 'refused: install folder field did not take the lab path' $now; Save 'refused'; exit 4 }
			[void](Press $win 1); Note 'set install folder and clicked Next' $now
		}
		'memories' {
			$fields = Edits $win
			if ($fields.Count -ne 1) { Note 'refused: expected one folder field on the Memories page' $fields.Count; Save 'refused'; exit 4 }
			$offered = GetText $fields[0]
			Note 'memories page default' $offered
			SetText $fields[0] $MemoriesDir
			Start-Sleep -Milliseconds 400
			$now = GetText $fields[0]
			if ($now -ne $MemoriesDir) { Note 'refused: Memories folder field did not take the lab path' $now; Save 'refused'; exit 4 }
			Note 'memories page text after typing' (Texts $win)
			[void](Press $win 1); Note 'set Memories folder and clicked Next/Install' $now
		}
		'finish' {
			foreach ($e in All $win) {
				# BM_SETCHECK 0: the app must not be started by setup.
				if ($e.Current.Name -like 'Run *' -and $e.Current.ClassName -eq 'Button' -and (Checked $e) -eq 1) { [void][NsisF]::SendMessage([IntPtr]$e.Current.NativeWindowHandle, 0x00F1, [IntPtr]::Zero, [IntPtr]::Zero); Note 'cleared the Run checkbox' $e.Current.Name }
			}
			Start-Sleep -Milliseconds 300
			$stillChecked = @(All $win | Where-Object { $_.Current.Name -like 'Run *' -and $_.Current.ClassName -eq 'Button' -and (Checked $_) -eq 1 }).Count
			if ($stillChecked -gt 0) { Note 'refused: the Run checkbox could not be cleared' $null; Save 'refused'; exit 4 }
			[void](Press $win 1); Note 'clicked Finish' $null
			for ($i = 0; $i -lt 20 -and (Get-Process -Id $InstallerPid -ErrorAction SilentlyContinue); $i++) { Start-Sleep -Milliseconds 500 }
			if (Get-Process -Id $InstallerPid -ErrorAction SilentlyContinue) { Note 'the wizard did not close after Finish' $null; Save 'timeout'; exit 5 }
			Save 'finished'; exit 0
		}
		default { Start-Sleep -Milliseconds 600 }
	}
	Start-Sleep -Milliseconds 400
}
Note 'timeout' (Texts (Get-Win)); Save 'timeout'; exit 5
