#import <Foundation/Foundation.h>
#import <Network/Network.h>
#include <stdint.h>

extern void ppNetworkChanged(uintptr_t handle, int available);

@interface PPNetworkMonitor : NSObject
@property (nonatomic, strong) nw_path_monitor_t monitor;
@property (nonatomic, strong) dispatch_queue_t queue;
@property (nonatomic) uintptr_t handle;
@property (nonatomic) BOOL active;
@end

@implementation PPNetworkMonitor
@end

void *ppNetworkStart(uintptr_t handle) {
    PPNetworkMonitor *state = [PPNetworkMonitor new];
    state.monitor = nw_path_monitor_create();
    if (!state.monitor) return NULL;
    state.queue = dispatch_queue_create("io.github.yebi511.PortPilot.network", DISPATCH_QUEUE_SERIAL);
    state.handle = handle;
    state.active = YES;
    __weak PPNetworkMonitor *weakState = state;
    nw_path_monitor_set_update_handler(state.monitor, ^(nw_path_t path) {
        PPNetworkMonitor *current = weakState;
        if (current && current.active) {
            ppNetworkChanged(current.handle, nw_path_get_status(path) == nw_path_status_satisfied);
        }
    });
    nw_path_monitor_set_queue(state.monitor, state.queue);
    nw_path_monitor_start(state.monitor);
    return (__bridge_retained void *)state;
}

void ppNetworkStop(void *pointer) {
    PPNetworkMonitor *state = (__bridge_transfer PPNetworkMonitor *)pointer;
    dispatch_sync(state.queue, ^{
        state.active = NO;
        nw_path_monitor_cancel(state.monitor);
    });
}
