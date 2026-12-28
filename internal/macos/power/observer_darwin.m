#import <AppKit/AppKit.h>
#include <stdint.h>

extern void ppPowerChanged(uintptr_t handle, int sleeping);

@interface PPPowerObserver : NSObject
@property (nonatomic, strong) NSNotificationCenter *center;
@property (nonatomic, strong) id sleepToken;
@property (nonatomic, strong) id wakeToken;
@property (nonatomic, strong) dispatch_queue_t queue;
@property (nonatomic) uintptr_t handle;
@property (nonatomic) BOOL active;
@end

@implementation PPPowerObserver
@end

void *ppPowerStart(uintptr_t handle) {
    PPPowerObserver *state = [PPPowerObserver new];
    state.center = NSWorkspace.sharedWorkspace.notificationCenter;
    state.queue = dispatch_queue_create("io.github.yebi511.PortPilot.power", DISPATCH_QUEUE_SERIAL);
    state.handle = handle;
    state.active = YES;
    __weak PPPowerObserver *weakState = state;
    void (^notify)(BOOL) = ^(BOOL sleeping) {
        PPPowerObserver *current = weakState;
        if (current) {
            dispatch_async(current.queue, ^{
                if (current.active) ppPowerChanged(current.handle, sleeping);
            });
        }
    };
    state.sleepToken = [state.center addObserverForName:NSWorkspaceWillSleepNotification object:nil queue:nil usingBlock:^(NSNotification *note) {
        notify(YES);
    }];
    state.wakeToken = [state.center addObserverForName:NSWorkspaceDidWakeNotification object:nil queue:nil usingBlock:^(NSNotification *note) {
        notify(NO);
    }];
    return (__bridge_retained void *)state;
}

void ppPowerStop(void *pointer) {
    PPPowerObserver *state = (__bridge_transfer PPPowerObserver *)pointer;
    [state.center removeObserver:state.sleepToken];
    [state.center removeObserver:state.wakeToken];
    dispatch_sync(state.queue, ^{ state.active = NO; });
}

void ppPowerPostNotification(int sleeping) {
    [NSWorkspace.sharedWorkspace.notificationCenter postNotificationName:(sleeping ? NSWorkspaceWillSleepNotification : NSWorkspaceDidWakeNotification) object:nil];
}
