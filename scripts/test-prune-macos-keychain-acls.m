#define ACL_TEST
#import "prune-macos-keychain-acls.m"
#include <assert.h>
#include <unistd.h>

int main(int argc, char **argv) {
    @autoreleasepool {
        assert(argc == 2);
        assert(!reason(0) && !reason(errSecAuthFailed));
        assert(reason(errSecCSStaticCodeNotFound) && reason(CSSMERR_CSP_VERIFY_FAILED));
        assert(!absolutePath([NSData data]));
        assert(!absolutePath([NSData dataWithBytes:"/a\0b" length:5]));
        assert(!absolutePath([NSData dataWithBytes:"/a" length:2]));
        assert(!absolutePath([NSData dataWithBytes:"group" length:6]));

        SecTrustedApplicationRef stale = NULL, valid = NULL;
        CHECK(SecTrustedApplicationCreateFromPath(argv[1], &stale));
        CHECK(SecTrustedApplicationCreateFromPath("/usr/bin/security", &valid));
        assert(unlink(argv[1]) == 0);
        for (int mixed = 0; mixed <= 1; mixed++) {
            NSArray *apps = mixed ? @[(__bridge id)stale, (__bridge id)valid] : @[(__bridge id)stale];
            SecAccessRef access = NULL;
            CHECK(SecAccessCreate(CFSTR("fixture"), (__bridge CFArrayRef)apps, &access));
            Counts first = {0}, second = {0};
            NSCountedSet *expected = inspectAccess(access, @"fixture", &first);
            assert(first.stale == 1 && first.empty == (unsigned)!mixed);
            // Re-reading an empty array as NULL must fail this comparison.
            NSCountedSet *actual = inspectAccess(access, @"fixture", &second);
            assert(!second.stale && !second.unknown && [expected isEqualToSet:actual]);
            CFRelease(access);
        }
        CFRelease(valid);
        CFRelease(stale);
    }
    return 0;
}
