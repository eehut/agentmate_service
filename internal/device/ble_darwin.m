//go:build darwin && cgo

#import <Foundation/Foundation.h>
#import <CoreBluetooth/CoreBluetooth.h>
#include <stdlib.h>
#include <string.h>

static NSString *const kAMServiceUUID = @"fd620001-9c4e-4b3a-8f1a-41474d415445";
static NSString *const kAMRXCharUUID  = @"fd620002-9c4e-4b3a-8f1a-41474d415445";
static NSString *const kAMTXCharUUID  = @"fd620003-9c4e-4b3a-8f1a-41474d415445";

static NSString *AMHexFromData(NSData *data) {
    if (!data || data.length == 0) return @"";
    const uint8_t *bytes = (const uint8_t *)data.bytes;
    NSMutableString *hex = [NSMutableString stringWithCapacity:data.length * 2];
    for (NSUInteger i = 0; i < data.length; i++) {
        [hex appendFormat:@"%02x", bytes[i]];
    }
    return hex;
}

@class AMDeviceCentral;

@interface AMDeviceLink : NSObject <CBPeripheralDelegate>
@property(nonatomic, weak) AMDeviceCentral *owner;
@property(nonatomic, strong) CBPeripheral *peripheral;
@property(nonatomic, strong) CBCharacteristic *rxChar;
@property(nonatomic, strong) CBCharacteristic *txChar;
@property(nonatomic, strong) NSCondition *cond;
@property(nonatomic, strong) NSMutableArray<NSData *> *rxQueue;
@property(nonatomic, strong) dispatch_semaphore_t readySem;
@property(nonatomic, strong) dispatch_semaphore_t writeSem;
@property(nonatomic, copy) NSString *readyError;
@property(nonatomic, copy) NSString *writeError;
@property(nonatomic) BOOL readySignaled;
@property(nonatomic) BOOL writePending;
@property(nonatomic) BOOL closed;
- (void)failReady:(NSString *)reason;
- (void)markClosed:(NSString *)reason;
@end

@implementation AMDeviceLink
- (instancetype)initWithOwner:(AMDeviceCentral *)owner peripheral:(CBPeripheral *)peripheral {
    if ((self = [super init])) {
        _owner = owner;
        _peripheral = peripheral;
        _cond = [[NSCondition alloc] init];
        _rxQueue = [NSMutableArray array];
        _readySem = dispatch_semaphore_create(0);
        _writeSem = dispatch_semaphore_create(0);
    }
    return self;
}

- (void)failReady:(NSString *)reason {
    [self.cond lock];
    if (!self.readySignaled) {
        self.readyError = reason ?: @"Bluetooth GATT setup failed";
        self.readySignaled = YES;
        dispatch_semaphore_signal(self.readySem);
    }
    [self.cond unlock];
}

- (void)markClosed:(NSString *)reason {
    [self.cond lock];
    BOOL wasClosed = self.closed;
    self.closed = YES;
    if (!self.readySignaled) {
        self.readyError = reason ?: @"Bluetooth connection closed";
        self.readySignaled = YES;
        dispatch_semaphore_signal(self.readySem);
    }
    if (self.writePending) {
        self.writePending = NO;
        self.writeError = reason ?: @"Bluetooth connection closed";
        dispatch_semaphore_signal(self.writeSem);
    }
    if (!wasClosed) {
        [self.cond broadcast];
    }
    [self.cond unlock];
}

- (void)peripheral:(CBPeripheral *)peripheral didDiscoverServices:(NSError *)error {
    if (error || peripheral.services.count == 0) {
        [self failReady:error.localizedDescription ?: @"AgentMate BLE service not found"];
        return;
    }
    CBUUID *target = [CBUUID UUIDWithString:kAMServiceUUID];
    for (CBService *svc in peripheral.services) {
        if ([svc.UUID isEqual:target]) {
            [peripheral discoverCharacteristics:@[[CBUUID UUIDWithString:kAMRXCharUUID],
                                                  [CBUUID UUIDWithString:kAMTXCharUUID]]
                                     forService:svc];
            return;
        }
    }
    [self failReady:@"AgentMate BLE service missing"];
}

- (void)peripheral:(CBPeripheral *)peripheral didDiscoverCharacteristicsForService:(CBService *)service error:(NSError *)error {
    if (error) {
        [self failReady:error.localizedDescription];
        return;
    }
    CBUUID *rxID = [CBUUID UUIDWithString:kAMRXCharUUID];
    CBUUID *txID = [CBUUID UUIDWithString:kAMTXCharUUID];
    for (CBCharacteristic *ch in service.characteristics) {
        if ([ch.UUID isEqual:rxID]) self.rxChar = ch;
        if ([ch.UUID isEqual:txID]) self.txChar = ch;
    }
    if (!self.rxChar || !self.txChar) {
        [self failReady:@"AgentMate BLE characteristics missing"];
        return;
    }
    [peripheral setNotifyValue:YES forCharacteristic:self.txChar];
}

- (void)peripheral:(CBPeripheral *)peripheral didUpdateNotificationStateForCharacteristic:(CBCharacteristic *)characteristic error:(NSError *)error {
    if (![characteristic.UUID isEqual:[CBUUID UUIDWithString:kAMTXCharUUID]]) return;
    if (error || !characteristic.isNotifying) {
        [self failReady:error.localizedDescription ?: @"could not subscribe to BLE notifications"];
        return;
    }
    [self.cond lock];
    if (!self.readySignaled) {
        self.readySignaled = YES;
        dispatch_semaphore_signal(self.readySem);
    }
    [self.cond unlock];
}

- (void)peripheral:(CBPeripheral *)peripheral didUpdateValueForCharacteristic:(CBCharacteristic *)characteristic error:(NSError *)error {
    if (error || !characteristic.value || characteristic.value.length == 0) return;
    if (![characteristic.UUID isEqual:[CBUUID UUIDWithString:kAMTXCharUUID]]) return;
    NSData *copy = [characteristic.value copy];
    [self.cond lock];
    if (!self.closed && self.rxQueue.count < 256) {
        [self.rxQueue addObject:copy];
        [self.cond signal];
    }
    [self.cond unlock];
}

- (void)peripheral:(CBPeripheral *)peripheral didWriteValueForCharacteristic:(CBCharacteristic *)characteristic error:(NSError *)error {
    if (![characteristic.UUID isEqual:[CBUUID UUIDWithString:kAMRXCharUUID]]) return;
    [self.cond lock];
    if (self.writePending) {
        self.writePending = NO;
        self.writeError = error ? (error.localizedDescription ?: @"BLE write error") : nil;
        dispatch_semaphore_signal(self.writeSem);
    }
    [self.cond unlock];
}
@end

@interface AMDeviceCentral : NSObject <CBCentralManagerDelegate>
@property(nonatomic, strong) dispatch_queue_t queue;
@property(nonatomic, strong) CBCentralManager *central;
@property(nonatomic, strong) NSMutableDictionary<NSString *, NSMutableDictionary *> *discoveries;
@property(nonatomic, strong) NSMutableDictionary<NSString *, CBPeripheral *> *peripherals;
@property(nonatomic, strong) NSMutableDictionary<NSString *, AMDeviceLink *> *activeLinks;
@property(nonatomic) CBManagerState cachedState;
@property(nonatomic) BOOL wantScan;
@property(nonatomic) BOOL isScanning;
@end

@implementation AMDeviceCentral
- (instancetype)init {
    if ((self = [super init])) {
        _queue = dispatch_queue_create("com.agentmate.device.ble", DISPATCH_QUEUE_SERIAL);
        _discoveries = [NSMutableDictionary dictionary];
        _peripherals = [NSMutableDictionary dictionary];
        _activeLinks = [NSMutableDictionary dictionary];
        _cachedState = CBManagerStateUnknown;
        dispatch_sync(_queue, ^{
            self.central = [[CBCentralManager alloc] initWithDelegate:self
                                                                queue:self.queue
                                                              options:@{CBCentralManagerOptionShowPowerAlertKey: @NO}];
            self.cachedState = self.central.state;
        });
    }
    return self;
}

- (void)syncScanStateLocked {
    if (self.wantScan && self.central.state == CBManagerStatePoweredOn) {
        if (!self.isScanning) {
            [self.central scanForPeripheralsWithServices:@[[CBUUID UUIDWithString:kAMServiceUUID]]
                                                 options:@{CBCentralManagerScanOptionAllowDuplicatesKey: @YES}];
            self.isScanning = YES;
        }
    } else {
        if (self.isScanning) {
            if (self.central.state == CBManagerStatePoweredOn) {
                [self.central stopScan];
            }
            self.isScanning = NO;
        }
    }
}

- (void)centralManagerDidUpdateState:(CBCentralManager *)central {
    self.cachedState = central.state;
    if (central.state != CBManagerStatePoweredOn) {
        self.isScanning = NO;
        NSArray<AMDeviceLink *> *links = [self.activeLinks allValues];
        [self.activeLinks removeAllObjects];
        for (AMDeviceLink *link in links) {
            [link markClosed:@"Bluetooth adapter unavailable"];
        }
        return;
    }
    [self syncScanStateLocked];
}

- (void)centralManager:(CBCentralManager *)central
 didDiscoverPeripheral:(CBPeripheral *)peripheral
     advertisementData:(NSDictionary<NSString *,id> *)advertisementData
                  RSSI:(NSNumber *)RSSI {
    NSString *key = [peripheral.identifier.UUIDString lowercaseString];
    if (!key) return;
    self.peripherals[key] = peripheral;

    NSString *advName = advertisementData[CBAdvertisementDataLocalNameKey];
    if (![advName isKindOfClass:[NSString class]] || advName.length == 0) {
        advName = peripheral.name ?: @"";
    }
    NSData *mfg = advertisementData[CBAdvertisementDataManufacturerDataKey];
    NSString *mfgHex = [mfg isKindOfClass:[NSData class]] ? AMHexFromData(mfg) : @"";
    int rssiVal = [RSSI isKindOfClass:[NSNumber class]] ? [RSSI intValue] : 0;
    if (rssiVal == 127) rssiVal = 0; // CoreBluetooth 127 means RSSI unavailable.

    NSMutableDictionary *entry = self.discoveries[key];
    if (!entry) {
        entry = [NSMutableDictionary dictionary];
        self.discoveries[key] = entry;
    }
    entry[@"identifier"] = peripheral.identifier.UUIDString;
    if (advName.length > 0) {
        entry[@"name"] = advName;
    } else if (!entry[@"name"]) {
        entry[@"name"] = @"";
    }
    if (rssiVal != 0 || !entry[@"rssi"]) {
        entry[@"rssi"] = @(rssiVal);
    }
    if (mfgHex.length > 0) {
        entry[@"mfg_hex"] = mfgHex;
    } else if (!entry[@"mfg_hex"]) {
        entry[@"mfg_hex"] = @"";
    }
    entry[@"seen_at"] = @([[NSDate date] timeIntervalSince1970]);
}

- (void)centralManager:(CBCentralManager *)central didConnectPeripheral:(CBPeripheral *)peripheral {
    NSString *key = [peripheral.identifier.UUIDString lowercaseString];
    AMDeviceLink *link = self.activeLinks[key];
    if (!link) {
        [central cancelPeripheralConnection:peripheral];
        return;
    }
    peripheral.delegate = link;
    [peripheral discoverServices:@[[CBUUID UUIDWithString:kAMServiceUUID]]];
}

- (void)centralManager:(CBCentralManager *)central didFailToConnectPeripheral:(CBPeripheral *)peripheral error:(NSError *)error {
    NSString *key = [peripheral.identifier.UUIDString lowercaseString];
    AMDeviceLink *link = self.activeLinks[key];
    [self.activeLinks removeObjectForKey:key];
    [link failReady:error.localizedDescription ?: @"failed to connect Bluetooth peripheral"];
}

- (void)centralManager:(CBCentralManager *)central didDisconnectPeripheral:(CBPeripheral *)peripheral error:(NSError *)error {
    NSString *key = [peripheral.identifier.UUIDString lowercaseString];
    AMDeviceLink *link = self.activeLinks[key];
    [self.activeLinks removeObjectForKey:key];
    [link markClosed:error.localizedDescription ?: @"Bluetooth peripheral disconnected"];
}
@end

void *am_ble_central_create(void) {
    @autoreleasepool {
        AMDeviceCentral *c = [[AMDeviceCentral alloc] init];
        return (__bridge_retained void *)c;
    }
}

void am_ble_central_destroy(void *handle) {
    if (!handle) return;
    @autoreleasepool {
        AMDeviceCentral *c = (__bridge_transfer AMDeviceCentral *)handle;
        dispatch_sync(c.queue, ^{
            c.wantScan = NO;
            [c syncScanStateLocked];
            NSArray<AMDeviceLink *> *links = [c.activeLinks allValues];
            [c.activeLinks removeAllObjects];
            for (AMDeviceLink *link in links) {
                [link markClosed:@"Bluetooth manager closed"];
                if (link.peripheral) {
                    link.peripheral.delegate = nil;
                    [c.central cancelPeripheralConnection:link.peripheral];
                }
            }
            c.central.delegate = nil;
        });
    }
}

const char *am_ble_central_state(void *handle) {
    if (!handle) return "unsupported";
    AMDeviceCentral *c = (__bridge AMDeviceCentral *)handle;
    switch (c.cachedState) {
        case CBManagerStatePoweredOn:    return "powered_on";
        case CBManagerStatePoweredOff:   return "powered_off";
        case CBManagerStateUnauthorized: return "unauthorized";
        case CBManagerStateUnsupported:  return "unsupported";
        case CBManagerStateResetting:    return "resetting";
        default:                         return "unknown";
    }
}

int am_ble_central_set_scan(void *handle, int active) {
    if (!handle) return -1;
    @autoreleasepool {
        AMDeviceCentral *c = (__bridge AMDeviceCentral *)handle;
        dispatch_async(c.queue, ^{
            c.wantScan = (active != 0);
            [c syncScanStateLocked];
        });
        return 0;
    }
}

char *am_ble_central_discoveries_json(void *handle) {
    if (!handle) return strdup("[]");
    @autoreleasepool {
        AMDeviceCentral *c = (__bridge AMDeviceCentral *)handle;
        __block NSData *jsonData = nil;
        dispatch_sync(c.queue, ^{
            NSTimeInterval cutoff = [[NSDate date] timeIntervalSince1970] - 45.0;
            NSMutableArray *rows = [NSMutableArray array];
            NSMutableArray *staleKeys = [NSMutableArray array];
            for (NSString *key in c.discoveries) {
                NSDictionary *row = c.discoveries[key];
                double seen = [row[@"seen_at"] doubleValue];
                if (seen < cutoff) {
                    [staleKeys addObject:key];
                    continue;
                }
                [rows addObject:row];
            }
            for (NSString *k in staleKeys) {
                [c.discoveries removeObjectForKey:k];
            }
            jsonData = [NSJSONSerialization dataWithJSONObject:rows options:0 error:nil];
        });
        if (!jsonData) return strdup("[]");
        char *out = (char *)malloc(jsonData.length + 1);
        if (!out) return strdup("[]");
        memcpy(out, jsonData.bytes, jsonData.length);
        out[jsonData.length] = '\0';
        return out;
    }
}

void *am_ble_connect(void *central_handle, const char *uuid_str, int timeout_ms, char **err_out) {
    if (!central_handle || !uuid_str) {
        if (err_out) *err_out = strdup("invalid BLE connect arguments");
        return NULL;
    }
    @autoreleasepool {
        AMDeviceCentral *c = (__bridge AMDeviceCentral *)central_handle;
        NSString *idStr = [NSString stringWithUTF8String:uuid_str];
        NSUUID *nsUUID = [[NSUUID alloc] initWithUUIDString:idStr];
        if (!nsUUID) {
            if (err_out) *err_out = strdup("invalid CoreBluetooth UUID");
            return NULL;
        }
        NSString *key = [nsUUID.UUIDString lowercaseString];
        __block AMDeviceLink *link = nil;
        __block NSString *immediateErr = nil;

        dispatch_sync(c.queue, ^{
            if (c.central.state != CBManagerStatePoweredOn) {
                immediateErr = @"Bluetooth is not powered on";
                return;
            }
            AMDeviceLink *old = c.activeLinks[key];
            if (old) {
                [c.activeLinks removeObjectForKey:key];
                [old markClosed:@"superseded by new connection"];
                if (old.peripheral) {
                    old.peripheral.delegate = nil;
                    [c.central cancelPeripheralConnection:old.peripheral];
                }
            }
            CBPeripheral *peripheral = c.peripherals[key];
            if (!peripheral) {
                NSArray<CBPeripheral *> *found = [c.central retrievePeripheralsWithIdentifiers:@[nsUUID]];
                if (found.count > 0) {
                    peripheral = found[0];
                    c.peripherals[key] = peripheral;
                }
            }
            if (!peripheral) {
                immediateErr = @"Bluetooth peripheral not in range";
                return;
            }
            link = [[AMDeviceLink alloc] initWithOwner:c peripheral:peripheral];
            c.activeLinks[key] = link;
            [c.central connectPeripheral:peripheral options:nil];
        });

        if (!link) {
            if (err_out) *err_out = strdup((immediateErr ?: @"BLE connect failed").UTF8String);
            return NULL;
        }

        dispatch_time_t deadline = dispatch_time(DISPATCH_TIME_NOW, (int64_t)timeout_ms * NSEC_PER_MSEC);
        long waited = dispatch_semaphore_wait(link.readySem, deadline);
        if (waited != 0 || link.readyError != nil || link.closed) {
            NSString *reason = link.readyError ?: @"Bluetooth GATT connection timeout";
            dispatch_sync(c.queue, ^{
                if (c.activeLinks[key] == link) {
                    [c.activeLinks removeObjectForKey:key];
                }
                [link markClosed:reason];
                if (link.peripheral) {
                    link.peripheral.delegate = nil;
                    [c.central cancelPeripheralConnection:link.peripheral];
                }
            });
            if (err_out) *err_out = strdup(reason.UTF8String);
            return NULL;
        }
        return (__bridge_retained void *)link;
    }
}

int am_ble_link_max_write(void *link_handle, int allow_fast) {
    if (!link_handle) return 20;
    @autoreleasepool {
        AMDeviceLink *link = (__bridge AMDeviceLink *)link_handle;
        AMDeviceCentral *c = link.owner;
        if (!c) return 20;
        __block NSUInteger maxLen = 20;
        dispatch_sync(c.queue, ^{
            if (!link.closed && link.peripheral.state == CBPeripheralStateConnected) {
                maxLen = [link.peripheral maximumWriteValueLengthForType:CBCharacteristicWriteWithResponse];
                if (allow_fast && (link.rxChar.properties & CBCharacteristicPropertyWriteWithoutResponse)) {
                    NSUInteger fastLen = [link.peripheral maximumWriteValueLengthForType:CBCharacteristicWriteWithoutResponse];
                    if (fastLen >= 20) maxLen = MIN(maxLen, fastLen);
                }
            }
        });
        if (maxLen < 20) maxLen = 20;
        if (maxLen > 512) maxLen = 512;
        return (int)maxLen;
    }
}

int am_ble_link_write(void *link_handle, const void *data, int len, int timeout_ms, int allow_fast, char **err_out) {
    if (!link_handle || !data || len <= 0) {
        if (err_out) *err_out = strdup("invalid BLE write");
        return -1;
    }
    @autoreleasepool {
        AMDeviceLink *link = (__bridge AMDeviceLink *)link_handle;
        AMDeviceCentral *c = link.owner;
        if (!c) {
            if (err_out) *err_out = strdup("BLE central closed");
            return -1;
        }
        NSData *payload = [NSData dataWithBytes:data length:(NSUInteger)len];
        // DATA has its own authenticated, post-flash ACK. Respect CoreBluetooth
        // flow control and fall back to a write request when credits run out.
        if (allow_fast) {
            __block BOOL sent = NO;
            dispatch_sync(c.queue, ^{
                CBPeripheral *peer = link.peripheral;
                if (!link.closed && peer.state == CBPeripheralStateConnected &&
                    (link.rxChar.properties & CBCharacteristicPropertyWriteWithoutResponse) &&
                    peer.canSendWriteWithoutResponse &&
                    payload.length <= [peer maximumWriteValueLengthForType:CBCharacteristicWriteWithoutResponse]) {
                    [peer writeValue:payload forCharacteristic:link.rxChar type:CBCharacteristicWriteWithoutResponse];
                    sent = YES;
                }
            });
            if (sent) return 0;
        }
        __block BOOL started = NO;

        [link.cond lock];
        if (!link.closed && !link.writePending) {
            link.writePending = YES;
            link.writeError = nil;
            started = YES;
        }
        [link.cond unlock];

        if (!started) {
            if (err_out) *err_out = strdup("BLE link closed or busy");
            return -1;
        }

        dispatch_async(c.queue, ^{
            if (link.closed || !link.rxChar || link.peripheral.state != CBPeripheralStateConnected) {
                [link markClosed:@"BLE peripheral disconnected"];
                return;
            }
            [link.peripheral writeValue:payload forCharacteristic:link.rxChar type:CBCharacteristicWriteWithResponse];
        });

        dispatch_time_t deadline = dispatch_time(DISPATCH_TIME_NOW, (int64_t)timeout_ms * NSEC_PER_MSEC);
        long waited = dispatch_semaphore_wait(link.writeSem, deadline);
        if (waited != 0) {
            [link markClosed:@"BLE write timeout"];
            if (err_out) *err_out = strdup("BLE write timeout");
            return -1;
        }
        if (link.writeError != nil) {
            if (err_out) *err_out = strdup(link.writeError.UTF8String);
            return -1;
        }
        return 0;
    }
}

int am_ble_link_read(void *link_handle, void *buf, int buf_cap, int timeout_ms) {
    if (!link_handle || !buf || buf_cap <= 0) return -1;
    @autoreleasepool {
        AMDeviceLink *link = (__bridge AMDeviceLink *)link_handle;
        NSDate *limit = [NSDate dateWithTimeIntervalSinceNow:(double)timeout_ms / 1000.0];
        [link.cond lock];
        while (link.rxQueue.count == 0 && !link.closed) {
            if (![link.cond waitUntilDate:limit]) {
                break;
            }
        }
        if (link.rxQueue.count > 0) {
            NSData *item = link.rxQueue[0];
            [link.rxQueue removeObjectAtIndex:0];
            [link.cond unlock];
            int n = (int)item.length;
            if (n > buf_cap) n = buf_cap;
            memcpy(buf, item.bytes, (size_t)n);
            return n;
        }
        BOOL closed = link.closed;
        [link.cond unlock];
        return closed ? -1 : 0;
    }
}

void am_ble_link_close(void *link_handle) {
    if (!link_handle) return;
    @autoreleasepool {
        AMDeviceLink *link = (__bridge AMDeviceLink *)link_handle;
        [link markClosed:@"BLE link closed"];
        AMDeviceCentral *c = link.owner;
        if (c) {
            dispatch_async(c.queue, ^{
                NSString *key = [link.peripheral.identifier.UUIDString lowercaseString];
                if (key && c.activeLinks[key] == link) {
                    [c.activeLinks removeObjectForKey:key];
                }
                if (link.peripheral) {
                    link.peripheral.delegate = nil;
                    if (c.central.state == CBManagerStatePoweredOn) {
                        [c.central cancelPeripheralConnection:link.peripheral];
                    }
                }
            });
        }
    }
}

void am_ble_link_release(void *link_handle) {
    if (!link_handle) return;
    @autoreleasepool {
        am_ble_link_close(link_handle);
        AMDeviceLink *link = (__bridge_transfer AMDeviceLink *)link_handle;
        (void)link;
    }
}
