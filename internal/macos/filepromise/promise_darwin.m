#import <AppKit/AppKit.h>
#include <stdint.h>
#include <stdlib.h>

extern char *ppFilePromiseWrite(uintptr_t handle, char *destination);
extern void ppFilePromiseState(uintptr_t handle, char *state);
extern void ppFilePromiseRelease(uintptr_t handle);

typedef struct {
    const char *name;
    const char *fileType;
    uintptr_t handle;
} PPPromiseItem;

@interface PPFilePromise : NSObject <NSFilePromiseProviderDelegate>
@property(nonatomic, assign) uintptr_t handle;
@property(nonatomic, copy) NSString *filename;
@property(nonatomic, copy) NSString *fileType;
@property(nonatomic, strong) NSOperationQueue *operationQueue;
@end

@implementation PPFilePromise

- (void)dealloc {
    if (_handle) {
        ppFilePromiseRelease(_handle);
    }
}
- (NSString *)filePromiseProvider:(NSFilePromiseProvider *)provider fileNameForType:(NSString *)type {
    return self.filename;
}
- (NSOperationQueue *)operationQueueForFilePromiseProvider:(NSFilePromiseProvider *)provider {
    return self.operationQueue;
}
- (void)filePromiseProvider:(NSFilePromiseProvider *)provider
          writePromiseToURL:(NSURL *)url
          completionHandler:(void (^)(NSError *))completionHandler {
    @autoreleasepool {
        char *message = ppFilePromiseWrite(self.handle, (char *)url.fileSystemRepresentation);
        if (!message) {
            completionHandler(nil);
            return;
        }
        NSString *description = [NSString stringWithUTF8String:message] ?: @"File transfer failed";
        free(message);
        completionHandler([NSError errorWithDomain:@"PortPilot.FilePromise"
                                              code:1
                                          userInfo:@{NSLocalizedDescriptionKey: description}]);
    }
}
@end

@interface PPFileDrag : NSObject <NSDraggingSource>
@property(nonatomic, strong) NSArray<PPFilePromise *> *promises;
@property(nonatomic, weak) NSWindow *window;
@property(nonatomic, assign) NSRect bounds;
@property(nonatomic, assign) BOOL gestureBegan;
- (void)state:(char *)state;
@end

@implementation PPFileDrag
- (void)state:(char *)state {
    ppFilePromiseState(self.promises.firstObject.handle, state);
}
- (NSDragOperation)draggingSession:(NSDraggingSession *)session
      sourceOperationMaskForDraggingContext:(NSDraggingContext)context {
    return context == NSDraggingContextOutsideApplication ? NSDragOperationCopy : NSDragOperationNone;
}
- (void)draggingSession:(NSDraggingSession *)session endedAtPoint:(NSPoint)point operation:(NSDragOperation)operation {
    [self state:operation == NSDragOperationNone ? "canceled" : "accepted"];
}
@end

static PPFileDrag *pendingDrag;
static id pendingMonitor;

static void clearPendingDrag(BOOL canceled) {
    PPFileDrag *source = pendingDrag;
    if (pendingMonitor) {
        [NSEvent removeMonitor:pendingMonitor];
        pendingMonitor = nil;
    }
    pendingDrag = nil;
    if (canceled && source) {
        [source state:"canceled"];
    }
}

static NSEvent *handlePromiseGesture(NSEvent *event) {
    PPFileDrag *source = pendingDrag;
    if (!source || event.window != source.window) {
        return event;
    }
    NSView *view = source.window.contentView;
    if (!view) {
        clearPendingDrag(YES);
        return event;
    }
    NSPoint point = [view convertPoint:event.locationInWindow fromView:nil];
    NSPoint cssPoint = view.isFlipped ? point : NSMakePoint(point.x, NSHeight(view.bounds) - point.y);
    if (event.type == NSEventTypeLeftMouseDown) {
        source.gestureBegan = NSIsEmptyRect(source.bounds) || NSPointInRect(cssPoint, source.bounds);
        if (!source.gestureBegan) {
            clearPendingDrag(YES);
        }
        return event;
    }
    if (event.type == NSEventTypeLeftMouseUp) {
        clearPendingDrag(YES);
        return event;
    }
    if (event.type != NSEventTypeLeftMouseDragged || !source.gestureBegan) {
        return event;
    }

    NSMutableArray<NSDraggingItem *> *items = [NSMutableArray arrayWithCapacity:source.promises.count];
    for (PPFilePromise *promise in source.promises) {
        NSFilePromiseProvider *provider = [[NSFilePromiseProvider alloc] initWithFileType:promise.fileType delegate:promise];
        // Keep the group and delegates alive until every receiver releases its
        // provider. The group does not retain its providers.
        provider.userInfo = source;
        NSDraggingItem *item = [[NSDraggingItem alloc] initWithPasteboardWriter:provider];
        NSImage *icon = [NSImage imageNamed:NSImageNameMultipleDocuments];
        [item setDraggingFrame:NSMakeRect(point.x - 16, point.y - 16, 32, 32) contents:icon];
        [items addObject:item];
    }
    clearPendingDrag(NO);
    [source state:"started"];
    [view beginDraggingSessionWithItems:items event:event source:source];
    return nil;
}

int ppArmFilePromises(void *window, PPPromiseItem *items, int count, double x, double y, double width, double height) {
    __block int armed = 0;
    void (^arm)(void) = ^{
        NSWindow *nativeWindow = (__bridge NSWindow *)window;
        if (!nativeWindow.contentView || count <= 0) {
            return;
        }
        NSMutableArray<PPFilePromise *> *promises = [NSMutableArray arrayWithCapacity:count];
        for (int i = 0; i < count; i++) {
            NSString *filename = [NSString stringWithUTF8String:items[i].name];
            NSString *type = [NSString stringWithUTF8String:items[i].fileType];
            if (!filename.length || !type.length) {
                return;
            }
            PPFilePromise *promise = [[PPFilePromise alloc] init];
            promise.filename = filename;
            promise.fileType = type;
            promise.operationQueue = [[NSOperationQueue alloc] init];
            promise.operationQueue.maxConcurrentOperationCount = 1;
            [promises addObject:promise];
        }
        clearPendingDrag(YES);
        PPFileDrag *source = [[PPFileDrag alloc] init];
        source.promises = promises;
        source.window = nativeWindow;
        source.bounds = NSMakeRect(x, y, width, height);
        // The probe may arm while the mouse is held.
        source.gestureBegan = NSIsEmptyRect(source.bounds);
        pendingDrag = source;
        pendingMonitor = [NSEvent addLocalMonitorForEventsMatchingMask:(NSEventMaskLeftMouseDown | NSEventMaskLeftMouseDragged | NSEventMaskLeftMouseUp)
                                                             handler:^NSEvent *(NSEvent *event) {
            return handlePromiseGesture(event);
        }];
        if (!pendingMonitor) {
            pendingDrag = nil;
            return;
        }
        for (int i = 0; i < count; i++) {
            promises[i].handle = items[i].handle;
        }
        armed = 1;
        __weak PPFileDrag *weakSource = source;
        dispatch_after(dispatch_time(DISPATCH_TIME_NOW, 60 * NSEC_PER_SEC), dispatch_get_main_queue(), ^{
            PPFileDrag *current = weakSource;
            if (current && pendingDrag == current) {
                clearPendingDrag(YES);
            }
        });
    };
    if ([NSThread isMainThread]) {
        arm();
    } else {
        dispatch_sync(dispatch_get_main_queue(), arm);
    }
    return armed;
}

void ppCancelFilePromises(void *window) {
    void (^cancel)(void) = ^{
        if (pendingDrag.window == (__bridge NSWindow *)window) {
            clearPendingDrag(YES);
        }
    };
    if ([NSThread isMainThread]) {
        cancel();
    } else {
        dispatch_sync(dispatch_get_main_queue(), cancel);
    }
}
