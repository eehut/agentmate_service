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
function Await($operation, [Type]$resultType) {
    $task = $asTask.MakeGenericMethod($resultType).Invoke($null, @($operation))
    if (-not $task.Wait(3000)) {
        try { $operation.Cancel() } catch {}
        throw 'Bluetooth operation timed out'
    }
    return $task.Result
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

# AEP queries expose link state. PnP presence alone also includes sleeping/paired devices.
$properties = [string[]]@('System.Devices.Aep.IsConnected', 'System.Devices.Aep.ContainerId',
    'System.Devices.Aep.Category', 'System.Devices.Aep.Bluetooth.Cod.Major',
    'System.Devices.Aep.Bluetooth.Cod.Minor', 'System.Devices.Aep.Bluetooth.Le.Appearance',
    'System.Devices.BatteryLife')
$query = '(System.Devices.Aep.ProtocolId:="{e0cbf06c-cd8b-4647-bb8a-263b43f0f974}" OR System.Devices.Aep.ProtocolId:="{bb7bb05e-5972-42b5-94fc-76eaa7084d49}") AND System.Devices.Aep.IsConnected:=System.StructuredQueryType.Boolean#True'
$found = @(Await ([Windows.Devices.Enumeration.DeviceInformation]::FindAllAsync($query, $properties,
    [Windows.Devices.Enumeration.DeviceInformationKind]::AssociationEndpoint)) ([Windows.Devices.Enumeration.DeviceInformationCollection]))

# Input class and battery can belong to a child devnode of the same container.
$containers = @{}
if (Get-Command Get-PnpDevice -ErrorAction SilentlyContinue) {
    foreach ($node in @(Get-PnpDevice -PresentOnly | Where-Object { $_.Class -in @('Keyboard','Mouse','Bluetooth','HIDClass') })) {
        try {
            $props = @(Get-PnpDeviceProperty -InstanceId $node.InstanceId -KeyName 'DEVPKEY_Device_ContainerId','{104EA319-6EE2-4701-BD47-8DDBF425BBE5} 2' -ErrorAction SilentlyContinue)
            $key = [string]($props | Where-Object { $_.KeyName -eq 'DEVPKEY_Device_ContainerId' } | Select-Object -First 1).Data
            if (-not $key -or $key -eq '00000000-0000-0000-0000-000000000000') { continue }
            if (-not $containers.ContainsKey($key)) { $containers[$key] = @{ kinds=@(); battery=$null } }
            if ($node.Class -in @('Keyboard','Mouse')) { $containers[$key].kinds += $node.Class }
            # Windows may resolve the numeric property key to a canonical name.
            foreach ($property in $props) {
                if ($property.KeyName -eq 'DEVPKEY_Device_ContainerId') { continue }
                $battery = Number $property.Data
                if ($null -ne $battery) { $containers[$key].battery = $battery }
            }
        } catch { }
    }
}
$result = @()
$deadline = [DateTime]::UtcNow.AddSeconds(12)
foreach ($device in $found) {
    $p = $device.Properties
    if ($p['System.Devices.Aep.IsConnected'] -ne $true) { continue }
    $kind = ''
    $appearance = $p['System.Devices.Aep.Bluetooth.Le.Appearance']
    if ($appearance -eq 961) { $kind = 'keyboard' }
    elseif ($appearance -eq 962) { $kind = 'mouse' }
    if (-not $kind -and $p['System.Devices.Aep.Bluetooth.Cod.Major'] -eq 5) {
        switch (([int]$p['System.Devices.Aep.Bluetooth.Cod.Minor'] -shr 4) -band 3) {
            1 { $kind = 'keyboard' } 2 { $kind = 'mouse' } 3 { $kind = 'keyboard_mouse' }
        }
    }
    $container = $containers[[string]$p['System.Devices.Aep.ContainerId']]
    if (-not $kind -and $null -ne $container) {
        if ($container.kinds -contains 'Keyboard' -and $container.kinds -contains 'Mouse') { $kind = 'keyboard_mouse' }
        elseif ($container.kinds -contains 'Keyboard') { $kind = 'keyboard' }
        elseif ($container.kinds -contains 'Mouse') { $kind = 'mouse' }
    }
    if (-not $kind) {
        $categories = [string]::Join(' ', [string[]]$p['System.Devices.Aep.Category'])
        if ($categories -match '(?i)keyboard') { $kind = 'keyboard' }
        elseif ($categories -match '(?i)mouse') { $kind = 'mouse' }
    }
    if (-not $kind) { continue }
    $battery = Number $p['System.Devices.BatteryLife']
    if ($null -eq $battery -and $null -ne $container) { $battery = $container.battery }
    $source = 'windows-system'
    $note = ''
    if ($null -eq $battery -and [DateTime]::UtcNow -lt $deadline) {
        $ble = $null
        $services = $null
        try {
            $ble = Await ([Windows.Devices.Bluetooth.BluetoothLEDevice]::FromIdAsync($device.Id)) ([Windows.Devices.Bluetooth.BluetoothLEDevice])
            if ($null -ne $ble -and $ble.ConnectionStatus -eq [Windows.Devices.Bluetooth.BluetoothConnectionStatus]::Connected) {
                $services = Await ($ble.GetGattServicesForUuidAsync([guid]'0000180f-0000-1000-8000-00805f9b34fb')) ([Windows.Devices.Bluetooth.GenericAttributeProfile.GattDeviceServicesResult])
                if ($services.Status -eq [Windows.Devices.Bluetooth.GenericAttributeProfile.GattCommunicationStatus]::Success) {
                    foreach ($service in $services.Services) {
                        $chars = Await ($service.GetCharacteristicsForUuidAsync([guid]'00002a19-0000-1000-8000-00805f9b34fb')) ([Windows.Devices.Bluetooth.GenericAttributeProfile.GattCharacteristicsResult])
                        if ($chars.Status -ne [Windows.Devices.Bluetooth.GenericAttributeProfile.GattCommunicationStatus]::Success) { continue }
                        foreach ($characteristic in $chars.Characteristics) {
                            $read = Await ($characteristic.ReadValueAsync([Windows.Devices.Bluetooth.BluetoothCacheMode]::Uncached)) ([Windows.Devices.Bluetooth.GenericAttributeProfile.GattReadResult])
                            if ($read.Status -eq [Windows.Devices.Bluetooth.GenericAttributeProfile.GattCommunicationStatus]::Success -and $read.Value.Length -gt 0) {
                                $reader = [Windows.Storage.Streams.DataReader]::FromBuffer($read.Value)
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
    }
    if ($null -eq $battery -and -not $note) { $note = '系统未提供电量' }
    $result += @{ id=$device.Id; name=$device.Name; kind=$kind; connected=$true; battery=$battery; source=$source; note=$note }
}
ConvertTo-Json -InputObject @($result) -Depth 5 -Compress
