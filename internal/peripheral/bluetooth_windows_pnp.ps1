$ErrorActionPreference = 'Stop'
# Do not set [Console]::OutputEncoding here: assigning a UTF8Encoding instance was
# measured to slow every subsequent Get-PnpDevice/Get-PnpDeviceProperty (CIM/WMI)
# call roughly 4x (1.4s -> 5.8s), for no benefit — this script only ever emits ASCII
# JSON (hex address, kind, battery). The WinRT script keeps the setting because its
# note field can contain non-ASCII text.
function Number($value) {
    if ($null -eq $value -or $value -is [bool]) { return $null }
    $n = 0
    if ([int]::TryParse([string]$value, [ref]$n) -and $n -ge 0 -and $n -le 100) { return $n }
    return $null
}

# This script must stay WMI/PnP-only: mixing Get-PnpDevice calls with WinRT async
# operations in one PowerShell process slows both subsystems down several-fold
# (observed ~1.1s -> ~7s for DeviceInformation.FindAllAsync, and ~1.4s -> ~5.8s for
# Get-PnpDevice, depending on order). Discovery, connection state and the live GATT
# battery read therefore live in a separate WinRT-only script
# (bluetooth_windows_winrt.ps1), run as its own concurrent process; the two result
# sets are joined on Bluetooth address in Go.
#
# PnP exposes the Bluetooth address in both the radio device node and its HID child
# nodes, so kind and cached battery can be joined on address alone, without the
# unreliable DEVPKEY_Bluetooth_LastConnectedTime property (observed returning
# future-dated values) and without a per-node ContainerId lookup for every HID
# device on the system.
$btNodes = @{}
foreach ($node in @(Get-PnpDevice -PresentOnly -Class Bluetooth -ErrorAction SilentlyContinue)) {
    if ($node.InstanceId -match '^BTH(?:LE)?\\DEV_([0-9A-Fa-f]{12})\\') {
        $btNodes[$matches[1].ToLower()] = $node.InstanceId
    }
}
$kinds = @{}
foreach ($node in @(Get-PnpDevice -PresentOnly -ErrorAction SilentlyContinue | Where-Object { $_.Class -in @('Keyboard','Mouse') })) {
    if ($node.InstanceId -match '_DEV_VID&[0-9A-Fa-f]+_PID&[0-9A-Fa-f]+_REV&[0-9A-Fa-f]+_([0-9A-Fa-f]{12})&') {
        $addr = $matches[1].ToLower()
        if (-not $kinds.ContainsKey($addr)) { $kinds[$addr] = @() }
        $kinds[$addr] += $node.Class
    }
}

$addresses = @{}
foreach ($addr in $btNodes.Keys) { $addresses[$addr] = $true }
foreach ($addr in $kinds.Keys) { $addresses[$addr] = $true }

$result = @()
foreach ($addr in $addresses.Keys) {
    $kind = ''
    if ($kinds.ContainsKey($addr)) {
        $k = $kinds[$addr]
        if ($k -contains 'Keyboard' -and $k -contains 'Mouse') { $kind = 'keyboard_mouse' }
        elseif ($k -contains 'Keyboard') { $kind = 'keyboard' }
        elseif ($k -contains 'Mouse') { $kind = 'mouse' }
    }
    $battery = $null
    if ($btNodes.ContainsKey($addr)) {
        try {
            $pnpBattery = (Get-PnpDeviceProperty -InstanceId $btNodes[$addr] -KeyName 'DEVPKEY_Device_BatteryLevel' -ErrorAction SilentlyContinue).Data
            $battery = Number $pnpBattery
        } catch { }
    }
    $result += @{ address=$addr; kind=$kind; battery=$battery }
}
ConvertTo-Json -InputObject @($result) -Depth 5 -Compress
