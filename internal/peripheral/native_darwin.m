//go:build darwin && cgo

#import <Foundation/Foundation.h>
#import <CoreBluetooth/CoreBluetooth.h>
#import <IOKit/hid/IOHIDManager.h>
#import <IOKit/hid/IOHIDDevice.h>
#include <stdlib.h>
#include <string.h>

static NSString *AMAddress(NSString *s) {
    return [[s stringByReplacingOccurrencesOfString:@"-" withString:@":"] lowercaseString];
}
static BOOL AMHasBattery(NSDictionary *row) {
    id n = row[@"battery_percent"];
    return [n isKindOfClass:[NSNumber class]] && [n intValue] >= 0 && [n intValue] <= 100;
}
static id AMProperty(IOHIDDeviceRef device, CFStringRef key) {
    return (__bridge id)IOHIDDeviceGetProperty(device, key);
}

// Only Logitech vendor replies (report 0x11) are inspected. Pointer/keyboard
// input reports and unsolicited notifications are discarded immediately.
typedef struct {
    uint8_t feature, function;
    BOOL received, failed;
    uint8_t reply[16];
} AMHIDRequest;

static void AMHIDReply(void *context, IOReturn result, void *sender,
                       IOHIDReportType type, uint32_t reportID, uint8_t *report, CFIndex length) {
    if (result != kIOReturnSuccess || reportID != 0x11 || length < 8) return;
    AMHIDRequest *request = context;
    if (report[0] != 0x11 || (report[1] != 0xff && report[1] != 0x00)) return;
    if (report[2] == 0xff && report[3] == request->feature && report[4] == request->function) {
        request->received = YES; request->failed = YES; return;
    }
    if (report[2] != request->feature || report[3] != request->function) return;
    memcpy(request->reply, report + 4, MIN((CFIndex)sizeof(request->reply), length - 4));
    request->received = YES;
}

static BOOL AMHIDQuery(IOHIDDeviceRef device, AMHIDRequest *request,
                        uint8_t feature, uint8_t function, uint16_t featureID) {
    memset(request, 0, sizeof(*request));
    request->feature = feature;
    request->function = (function << 4) | 0x0e;
    uint8_t report[20] = {0x11, 0xff, feature, request->function};
    report[4] = featureID >> 8; report[5] = featureID & 0xff;
    // Output reports contain only feature lookup and battery get-status queries.
    if (IOHIDDeviceSetReport(device, kIOHIDReportTypeOutput, 0x11, report, sizeof(report)) != kIOReturnSuccess) return NO;
    CFAbsoluteTime deadline = CFAbsoluteTimeGetCurrent() + 0.45;
    while (!request->received && CFAbsoluteTimeGetCurrent() < deadline) {
        CFRunLoopRunInMode(kCFRunLoopDefaultMode, 0.02, true);
    }
    return request->received && !request->failed;
}

static void AMLogitechBattery(IOHIDDeviceRef device, NSMutableDictionary *row) {
    if (IOHIDDeviceOpen(device, kIOHIDOptionsTypeNone) != kIOReturnSuccess) {
        row[@"note"] = @"Logitech 电量接口不可用；请检查系统设置中的输入监控权限";
        return;
    }
    // Shared open: never seize a keyboard or mouse from the operating system.
    uint8_t buffer[64] = {0};
    AMHIDRequest request = {0};
    IOHIDDeviceRegisterInputReportCallback(device, buffer, sizeof(buffer), AMHIDReply, &request);
    IOHIDDeviceScheduleWithRunLoop(device, CFRunLoopGetCurrent(), kCFRunLoopDefaultMode);
    BOOL success = NO;
    for (int version = 0; version < 2 && !success; version++) {
        uint16_t featureID = version == 0 ? 0x1004 : 0x1000;
        if (!AMHIDQuery(device, &request, 0, 0, featureID) || request.reply[0] == 0) continue;
        uint8_t feature = request.reply[0];
        if (!AMHIDQuery(device, &request, feature, version == 0 ? 1 : 0, 0)) continue;
        int level = request.reply[0], status = request.reply[2];
        // 0x1000 reserves zero for an unknown level. 0x1004 may report a true 0%.
        if (level > 100 || (version == 1 && level == 0)) continue;
        row[@"battery_percent"] = @(level);
        row[@"source"] = @"logitech-hidpp";
        row[@"charging"] = @(version == 0 ? (status == 1 || status == 2) : (status == 1 || status == 2 || status == 4));
        [row removeObjectForKey:@"note"];
        success = YES;
    }
    if (!success) row[@"note"] = @"Logitech 电量暂不可读；设备可能休眠或不支持电量查询";
    IOHIDDeviceRegisterInputReportCallback(device, buffer, sizeof(buffer), NULL, NULL);
    IOHIDDeviceUnscheduleFromRunLoop(device, CFRunLoopGetCurrent(), kCFRunLoopDefaultMode);
    IOHIDDeviceClose(device, kIOHIDOptionsTypeNone);
}

static void AMHIDInventory(NSMutableDictionary<NSString *, NSMutableDictionary *> *inventory) {
    IOHIDManagerRef manager = IOHIDManagerCreate(kCFAllocatorDefault, kIOHIDOptionsTypeNone);
    if (!manager) return;
    NSArray *matches = @[
        @{@kIOHIDDeviceUsagePageKey:@1, @kIOHIDDeviceUsageKey:@2},
        @{@kIOHIDDeviceUsagePageKey:@1, @kIOHIDDeviceUsageKey:@6}
    ];
    IOHIDManagerSetDeviceMatchingMultiple(manager, (__bridge CFArrayRef)matches);
    CFSetRef devices = IOHIDManagerCopyDevices(manager);
    CFAbsoluteTime deadline = CFAbsoluteTimeGetCurrent() + 5;
    NSMutableSet *queried = [NSMutableSet set];
    if (devices) {
        for (id object in (__bridge NSSet *)devices) {
            IOHIDDeviceRef device = (__bridge IOHIDDeviceRef)object;
            NSString *transport = AMProperty(device, CFSTR(kIOHIDTransportKey));
            if (![transport isKindOfClass:[NSString class]] || [transport rangeOfString:@"Bluetooth" options:NSCaseInsensitiveSearch].location == NSNotFound) continue;
            BOOL keyboard = IOHIDDeviceConformsTo(device, 1, 6), mouse = IOHIDDeviceConformsTo(device, 1, 2);
            if (!keyboard && !mouse) continue;
            NSString *name = AMProperty(device, CFSTR(kIOHIDProductKey));
            NSString *address = AMProperty(device, CFSTR("DeviceAddress"));
            if (![address isKindOfClass:[NSString class]] || address.length == 0) continue;
            address = AMAddress(address);
            NSMutableDictionary *row = inventory[address];
            if (!row) {
                row = [@{@"address":address, @"name":[name isKindOfClass:[NSString class]] ? name : @"Bluetooth device",
                    @"kind":keyboard && mouse ? @"keyboard_mouse" : keyboard ? @"keyboard" : @"mouse"} mutableCopy];
                inventory[address] = row;
            }
            NSNumber *battery = AMProperty(device, CFSTR("BatteryPercent"));
            if (!AMHasBattery(row) && [battery isKindOfClass:[NSNumber class]] && battery.intValue >= 0 && battery.intValue <= 100) {
                row[@"battery_percent"] = battery; row[@"source"] = @"macos-hid";
            }
            NSNumber *vendor = AMProperty(device, CFSTR(kIOHIDVendorIDKey));
            if (!AMHasBattery(row) && vendor.intValue == 0x046d && ![queried containsObject:address] && CFAbsoluteTimeGetCurrent() < deadline) {
                [queried addObject:address];
                AMLogitechBattery(device, row);
            }
        }
        CFRelease(devices);
    }
    CFRelease(manager);
}

@interface AMBatteryReader : NSObject <CBCentralManagerDelegate, CBPeripheralDelegate>
@property(nonatomic, strong) CBCentralManager *central;
@property(nonatomic, strong) NSMutableDictionary<NSString *, NSMutableDictionary *> *inventory;
@property(nonatomic, strong) NSMutableDictionary<NSString *, NSMutableDictionary *> *targets;
@property(nonatomic, strong) NSMutableArray<CBPeripheral *> *peripherals;
@property(nonatomic, strong) NSMutableSet<NSString *> *pending;
@property(nonatomic, strong) dispatch_semaphore_t completion;
@property(nonatomic) BOOL started;
@end

@implementation AMBatteryReader
- (void)complete:(CBPeripheral *)peripheral note:(NSString *)note {
    NSString *key = peripheral.identifier.UUIDString;
    NSMutableDictionary *row = self.targets[key];
    if (!AMHasBattery(row) && note && !row[@"note"]) row[@"note"] = note;
    [self.pending removeObject:key];
    if (self.pending.count == 0) dispatch_semaphore_signal(self.completion);
}
- (void)centralManagerDidUpdateState:(CBCentralManager *)central {
    if (central.state == CBManagerStateUnknown || central.state == CBManagerStateResetting) return;
    if (self.started) return;
    self.started = YES;
    if (central.state != CBManagerStatePoweredOn) {
        NSString *note = central.state == CBManagerStateUnauthorized ? @"请在系统设置中允许 AgentMate 使用蓝牙" : @"蓝牙不可用或已关闭";
        for (NSMutableDictionary *row in self.inventory.allValues) if (!AMHasBattery(row) && !row[@"note"]) row[@"note"] = note;
        dispatch_semaphore_signal(self.completion);
        return;
    }
    NSArray<CBPeripheral *> *connected = [central retrieveConnectedPeripheralsWithServices:@[[CBUUID UUIDWithString:@"1812"], [CBUUID UUIDWithString:@"180F"]]];
    NSMutableDictionary<NSString *, NSNumber *> *nameCounts = [NSMutableDictionary dictionary];
    for (CBPeripheral *p in connected) if (p.name) nameCounts[p.name] = @([nameCounts[p.name] intValue] + 1);
    for (CBPeripheral *peripheral in connected) {
        NSArray *candidates = [self.inventory.allValues filteredArrayUsingPredicate:[NSPredicate predicateWithBlock:^BOOL(NSDictionary *r, NSDictionary *bindings) {
            return peripheral.name && [r[@"name"] isEqualToString:peripheral.name];
        }]];
        // CoreBluetooth does not expose the Bluetooth MAC address. Never assign
        // one device's battery to another identically named device.
        if (candidates.count != 1 || [nameCounts[peripheral.name ?: @""] intValue] != 1) {
            for (NSMutableDictionary *r in candidates) if (!AMHasBattery(r)) r[@"note"] = @"同名蓝牙设备无法安全匹配电量";
            continue;
        }
        NSMutableDictionary *row = candidates[0];
        if (AMHasBattery(row)) continue;
        NSString *key = peripheral.identifier.UUIDString;
        self.targets[key] = row;
        [self.pending addObject:key];
        [self.peripherals addObject:peripheral];
        peripheral.delegate = self;
        // Already connected to the OS; this establishes only our local GATT client.
        [central connectPeripheral:peripheral options:nil];
    }
    if (self.pending.count == 0) dispatch_semaphore_signal(self.completion);
}
- (void)centralManager:(CBCentralManager *)central didConnectPeripheral:(CBPeripheral *)peripheral {
    [peripheral discoverServices:@[[CBUUID UUIDWithString:@"180F"]]];
}
- (void)centralManager:(CBCentralManager *)central didFailToConnectPeripheral:(CBPeripheral *)peripheral error:(NSError *)error {
    [self complete:peripheral note:@"无法读取设备电量服务"];
}
- (void)centralManager:(CBCentralManager *)central didDisconnectPeripheral:(CBPeripheral *)peripheral error:(NSError *)error {
    [self complete:peripheral note:@"设备已断开"];
}
- (void)peripheral:(CBPeripheral *)peripheral didDiscoverServices:(NSError *)error {
    if (error || peripheral.services.count == 0) { [self complete:peripheral note:@"设备未提供标准 BLE 电量服务"]; return; }
    // Battery Level is a single percentage for the keyboard/mouse; do not guess
    // how to combine multiple independent batteries.
    [peripheral discoverCharacteristics:@[[CBUUID UUIDWithString:@"2A19"]] forService:peripheral.services[0]];
}
- (void)peripheral:(CBPeripheral *)peripheral didDiscoverCharacteristicsForService:(CBService *)service error:(NSError *)error {
    if (error || service.characteristics.count == 0) { [self complete:peripheral note:@"设备电量不可读"]; return; }
    CBCharacteristic *characteristic = service.characteristics[0];
    if (!(characteristic.properties & CBCharacteristicPropertyRead)) { [self complete:peripheral note:@"设备不支持读取电量"]; return; }
    [peripheral readValueForCharacteristic:characteristic];
}
- (void)peripheral:(CBPeripheral *)peripheral didUpdateValueForCharacteristic:(CBCharacteristic *)characteristic error:(NSError *)error {
    NSMutableDictionary *row = self.targets[peripheral.identifier.UUIDString];
    if (!error && characteristic.value.length == 1) {
        uint8_t battery = ((const uint8_t *)characteristic.value.bytes)[0];
        if (battery <= 100) {
            row[@"battery_percent"] = @(battery); row[@"source"] = @"ble-battery";
            [row removeObjectForKey:@"note"];
        }
    }
    [self complete:peripheral note:@"设备电量读取失败或未获授权"];
}
@end

char *am_bluetooth_scan(const char *input) {
    @autoreleasepool {
        NSData *data = [[NSString stringWithUTF8String:input] dataUsingEncoding:NSUTF8StringEncoding];
        NSArray *rows = [NSJSONSerialization JSONObjectWithData:data options:NSJSONReadingMutableContainers error:nil];
        NSMutableDictionary *inventory = [NSMutableDictionary dictionary];
        for (NSDictionary *r in rows) if ([r[@"address"] isKindOfClass:[NSString class]]) inventory[AMAddress(r[@"address"])] = [r mutableCopy];
        AMHIDInventory(inventory);
        BOOL missing = NO;
        for (NSDictionary *r in inventory.allValues) if (!AMHasBattery(r)) missing = YES;
        if (missing) {
            dispatch_queue_t queue = dispatch_queue_create("com.agentmate.bluetooth.battery", DISPATCH_QUEUE_SERIAL);
            AMBatteryReader *reader = [AMBatteryReader new];
            reader.inventory = inventory; reader.targets = [NSMutableDictionary dictionary];
            reader.peripherals = [NSMutableArray array]; reader.pending = [NSMutableSet set];
            reader.completion = dispatch_semaphore_create(0);
            dispatch_async(queue, ^{
                reader.central = [[CBCentralManager alloc] initWithDelegate:reader queue:queue options:@{CBCentralManagerOptionShowPowerAlertKey:@NO}];
            });
            dispatch_semaphore_wait(reader.completion, dispatch_time(DISPATCH_TIME_NOW, 6 * NSEC_PER_SEC));
            dispatch_sync(queue, ^{
                for (CBPeripheral *p in reader.peripherals) {
                    if ([reader.pending containsObject:p.identifier.UUIDString]) {
                        NSMutableDictionary *r = reader.targets[p.identifier.UUIDString];
                        if (!AMHasBattery(r) && !r[@"note"]) r[@"note"] = @"设备电量读取超时";
                    }
                    p.delegate = nil;
                    [reader.central cancelPeripheralConnection:p];
                }
                reader.central.delegate = nil;
                reader.central = nil;
            });
        }
        NSData *result = [NSJSONSerialization dataWithJSONObject:inventory.allValues options:0 error:nil];
        return result ? strdup([[NSString alloc] initWithData:result encoding:NSUTF8StringEncoding].UTF8String) : NULL;
    }
}
