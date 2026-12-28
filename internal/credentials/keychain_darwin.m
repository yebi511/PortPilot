#import <Foundation/Foundation.h>
#import <Security/Security.h>
#include <stdlib.h>
#include <string.h>

static NSDictionary *credentialQuery(const char *service, const char *account) {
    return @{
        (__bridge id)kSecClass: (__bridge id)kSecClassGenericPassword,
        (__bridge id)kSecAttrService: [NSString stringWithUTF8String:service],
        (__bridge id)kSecAttrAccount: [NSString stringWithUTF8String:account]
    };
}

OSStatus ppKeychainPut(const char *service, const char *account, const void *bytes, size_t length) {
    @autoreleasepool {
        NSDictionary *query = credentialQuery(service, account);
        NSData *secret = [NSData dataWithBytes:bytes length:length];
        NSDictionary *values = @{(__bridge id)kSecValueData: secret};
        OSStatus status = SecItemUpdate((__bridge CFDictionaryRef)query, (__bridge CFDictionaryRef)values);
        if (status != errSecItemNotFound) {
            return status;
        }

        NSMutableDictionary *newItem = [query mutableCopy];
        [newItem addEntriesFromDictionary:values];
        status = SecItemAdd((__bridge CFDictionaryRef)newItem, NULL);
        if (status == errSecDuplicateItem) {
            status = SecItemUpdate((__bridge CFDictionaryRef)query, (__bridge CFDictionaryRef)values);
        }
        return status;
    }
}

OSStatus ppKeychainGet(const char *service, const char *account, void **bytes, size_t *length) {
    @autoreleasepool {
        *bytes = NULL;
        *length = 0;
        NSMutableDictionary *query = [credentialQuery(service, account) mutableCopy];
        query[(__bridge id)kSecReturnData] = @YES;
        query[(__bridge id)kSecMatchLimit] = (__bridge id)kSecMatchLimitOne;
        CFTypeRef result = NULL;
        OSStatus status = SecItemCopyMatching((__bridge CFDictionaryRef)query, &result);
        if (status != errSecSuccess) {
            return status;
        }
        NSData *data = CFBridgingRelease(result);
        if (![data isKindOfClass:[NSData class]]) {
            return errSecDecode;
        }
        if (data.length == 0) {
            return errSecSuccess;
        }
        void *copy = malloc(data.length);
        if (!copy) {
            return errSecAllocate;
        }
        memcpy(copy, data.bytes, data.length);
        *bytes = copy;
        *length = data.length;
        return errSecSuccess;
    }
}

OSStatus ppKeychainDelete(const char *service, const char *account) {
    @autoreleasepool {
        return SecItemDelete((__bridge CFDictionaryRef)credentialQuery(service, account));
    }
}
