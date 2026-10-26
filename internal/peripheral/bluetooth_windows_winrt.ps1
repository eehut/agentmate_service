$ErrorActionPreference = 'Stop'
[Console]::OutputEncoding = New-Object System.Text.UTF8Encoding($false)
Add-Type -AssemblyName System.Runtime.WindowsRuntime
$null = [Windows.Devices.Enumeration.DeviceInformation, Windows.Devices.Enumeration, ContentType=WindowsRuntime]
$null = [Windows.Devices.Enumeration.DeviceInformationCollection, Windows.Devices.Enumeration, ContentType=WindowsRuntime]
$null = [Windows.Devices.Bluetooth.BluetoothLEDevice, Windows.Devices.Bluetooth, ContentType=WindowsRuntime]
$null = [Windows.Devices.Bluetooth.GenericAttributeProfile.GattDeviceServicesResult, Windows.Devices.Bluetooth, ContentType=WindowsRuntime]
$null = [Windows.Devices.Bluetooth.GenericAttributeProfile.GattCharacteristicsResult, Windows.Devices.Bluetooth, ContentType=WindowsRuntime]
$null = [Windows.Devices.Bluetooth.GenericAttributeProfile.GattReadResult, Windows.Devices.Bluetooth, ContentType=WindowsRuntime]
$null = [Windows.Storage.Streams.DataReader, Windows.Storage.Streams, ContentType=WindowsRuntime]
$asTask = [System.WindowsRuntimeSystemExtensions].GetMethods() | Where-Object {
    $_.Name -eq 'AsTask' -and $_.IsGenericMethod -and $_.GetGenericArguments().Count -eq 1 -and
    $_.GetParameters().Count -eq 1 -and $_.GetParameters()[0].ParameterType.Name -eq 'IAsyncOperation`1'
} | Select-Object -First 1
# PowerShell 5.1 cannot bind a projected IBuffer (System.__ComObject) to FromBuffer's
# parameter directly; late-bound Invoke with the value boxed as object is required.
$fromBuffer = [Windows.Storage.Streams.DataReader].GetMethod('FromBuffer')
function Await($operation, [Type]$resultType) {
    $task = $asTask.MakeGenericMethod($resultType).Invoke($null, @($operation))
    try {
        if (-not $task.Wait(3000)) {
            try { $operation.Cancel() } catch {}
            throw 'Bluetooth operation timed out'
        }
        return $task.Result
    } catch [System.AggregateException] {
        throw $_.Exception.InnerException
    }
}
function Number($value) {
    if ($null -eq $value -or $value -is [bool]) { return $null }
    $n = 0
    if ([int]::TryParse([string]$value, [ref]$n) -and $n -ge 0 -and $n -le 100) { return $n }
    return $null
}
function Dispose($object) {
    if ($null -ne $object -and $object -is [System.IDisposable]) { $object.Dispose() }
}

# The AEP (AssociationEndpoint) DeviceInformation.FindAllAsync overload has been
# observed to hang indefinitely (never leaving AsyncStatus.Started) under Windows
# PowerShell 5.1, unrelated to query complexity, apartment state, or Bluetooth
# permissions. Discovery below uses the plain FindAllAsync() overload instead, which
# is reliable, and connection state comes from BluetoothLEDevice.FromIdAsync, a
# separate working WinRT code path.
#
# This script must stay WinRT-only: Get-PnpDevice (WMI/CIM) calls made in the same
# process consistently slow the next FindAllAsync() from ~1.1s to ~7s, past Await's
# timeout. Kind classification and the cached-battery fallback live in a separate
# PnP-only script (bluetooth_windows_pnp.ps1) run as its own process, and the two
# result sets are joined on Bluetooth address in Go.
$found = @(Await ([Windows.Devices.Enumeration.DeviceInformation]::FindAllAsync()) ([Windows.Devices.Enumeration.DeviceInformationCollection]))

# One physical device can expose several matching interfaces; only probe each address once.
$candidates = @{}
foreach ($device in $found) {
    if ($device.Id -notmatch '\\\\\?\\BTH(?:LE)?#Dev_([0-9a-fA-F]{12})#') { continue }
    $addr = $matches[1].ToLower()
    if (-not $candidates.ContainsKey($addr)) {
        $candidates[$addr] = @{ id = $device.Id; name = $device.Name }
    }
}

$result = @()
$deadline = [DateTime]::UtcNow.AddSeconds(12)
foreach ($addr in $candidates.Keys) {
    $candidate = $candidates[$addr]
    $battery = $null
    $source = ''
    $note = ''
    $ble = $null
    $services = $null
    try {
        $ble = Await ([Windows.Devices.Bluetooth.BluetoothLEDevice]::FromIdAsync($candidate.id)) ([Windows.Devices.Bluetooth.BluetoothLEDevice])
        if ($null -eq $ble -or $ble.ConnectionStatus -ne [Windows.Devices.Bluetooth.BluetoothConnectionStatus]::Connected) {
            # Paired but not currently connected: matches the previous behavior of only
            # reporting devices the AEP query flagged as connected.
            continue
        }
        if ([DateTime]::UtcNow -lt $deadline) {
            $services = Await ($ble.GetGattServicesForUuidAsync([guid]'0000180f-0000-1000-8000-00805f9b34fb')) ([Windows.Devices.Bluetooth.GenericAttributeProfile.GattDeviceServicesResult])
            if ($null -ne $services -and $services.Status -eq [Windows.Devices.Bluetooth.GenericAttributeProfile.GattCommunicationStatus]::Success) {
                foreach ($service in $services.Services) {
                    $chars = Await ($service.GetCharacteristicsForUuidAsync([guid]'00002a19-0000-1000-8000-00805f9b34fb')) ([Windows.Devices.Bluetooth.GenericAttributeProfile.GattCharacteristicsResult])
                    if ($null -eq $chars -or $chars.Status -ne [Windows.Devices.Bluetooth.GenericAttributeProfile.GattCommunicationStatus]::Success) { continue }
                    foreach ($characteristic in $chars.Characteristics) {
                        $read = Await ($characteristic.ReadValueAsync([Windows.Devices.Bluetooth.BluetoothCacheMode]::Uncached)) ([Windows.Devices.Bluetooth.GenericAttributeProfile.GattReadResult])
                        if ($null -ne $read -and $read.Status -eq [Windows.Devices.Bluetooth.GenericAttributeProfile.GattCommunicationStatus]::Success -and $read.Value.Length -gt 0) {
                            $reader = $fromBuffer.Invoke($null, @([object]$read.Value))
                            try { $battery = Number ($reader.ReadByte()) } finally { Dispose $reader }
                            if ($null -ne $battery) { $source = 'ble-battery'; break }
                        }
                    }
                    if ($null -ne $battery) { break }
                }
            }
        }
    } catch { $note = '电量服务不可用、读取超时或未获授权' }
    finally {
        if ($null -ne $services) { foreach ($service in $services.Services) { Dispose $service } }
        Dispose $ble
    }

    $result += @{ address=$addr; name=$candidate.name; connected=$true; battery=$battery; source=$source; note=$note }
}
ConvertTo-Json -InputObject @($result) -Depth 5 -Compress
