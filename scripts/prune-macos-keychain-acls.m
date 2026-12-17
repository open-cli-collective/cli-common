// Local maintenance tool for legacy macOS file keychains. No secret data queries.
#import <Foundation/Foundation.h>
#import <Security/Security.h>

// Security.framework SPI from Apple's SecTrustedApplicationPriv.h. The public
// headers expose the path but cannot validate the original signing requirement.
extern OSStatus SecTrustedApplicationValidateWithPath(SecTrustedApplicationRef, const char *);
extern OSStatus SecTrustedApplicationCopyExternalRepresentation(SecTrustedApplicationRef, CFDataRef *);

#define CHECK(call) do { OSStatus status_ = (call); if (status_) { \
    fprintf(stderr, "%s failed (OSStatus %d). Stopping.\n", #call, (int)status_); \
    exit(1); } } while (0)

static void require(BOOL ok, const char *message) {
    if (!ok) {
        fprintf(stderr, "%s\n", message);
        exit(1);
    }
}

static const char *reason(OSStatus status) {
    switch (status) {
        case errSecCSStaticCodeNotFound: return "missing code";
        case CSSMERR_CSP_VERIFY_FAILED: return "identity mismatch";
        default: return NULL;
    }
}

// Non-path entries (including application groups) are opaque. Never validate
// against NULL, which can test the helper itself instead of the stored path.
static BOOL absolutePath(NSData *data) {
    const char *p = data.bytes;
    return data.length > 1 && p[0] == '/' && p[data.length-1] == 0 &&
           !memchr(p, 0, data.length-1);
}

static NSString *quoted(NSString *value) {
    NSData *json = [NSJSONSerialization dataWithJSONObject:value
                                                  options:NSJSONWritingFragmentsAllowed | NSJSONWritingWithoutEscapingSlashes error:nil];
    return [[NSString alloc] initWithData:json encoding:NSUTF8StringEncoding];
}

typedef struct {
    unsigned items, stale, empty, unknown;
} Counts;

// Plan on a detached SecAccess copy. Preserve null vs empty app lists, the
// complete identities of surviving apps, ACL permissions, labels (including
// partition lists), prompt flags and duplicate entries for read-back comparison.
static NSCountedSet *inspectAccess(SecAccessRef access, NSString *label, Counts *plan) {
    CFArrayRef list = NULL;
    CHECK(SecAccessCopyACLList(access, &list));
    NSCountedSet *snapshot = [NSCountedSet set];
    for (id entry in CFBridgingRelease(list)) {
        SecACLRef acl = (__bridge SecACLRef)entry;
        CFArrayRef apps = NULL;
        CFStringRef desc = NULL;
        SecKeychainPromptSelector prompt = 0;
        CHECK(SecACLCopyContents(acl, &apps, &desc, &prompt));
        NSArray *original = CFBridgingRelease(apps);
        NSString *description = CFBridgingRelease(desc);
        NSMutableArray *kept = [NSMutableArray array];
        NSMutableArray *identities = [NSMutableArray array];
        for (id obj in original) {
            SecTrustedApplicationRef app = (__bridge SecTrustedApplicationRef)obj;
            CFDataRef raw = NULL;
            CHECK(SecTrustedApplicationCopyData(app, &raw));
            NSData *path = CFBridgingRelease(raw);
            if (plan && absolutePath(path)) {
                OSStatus status = SecTrustedApplicationValidateWithPath(app, path.bytes);
                const char *why = reason(status);
                if (status) {
                    NSString *name = [NSString stringWithUTF8String:path.bytes] ?: @"<non-UTF8>";
                    printf("%s  %s (%d)  %s\n", label.UTF8String, why ?: "KEEP unknown status",
                           (int)status, quoted(name).UTF8String);
                    if (why) {
                        plan->stale++;
                        continue;
                    }
                    plan->unknown++;
                }
            }
            CFDataRef external = NULL;
            CHECK(SecTrustedApplicationCopyExternalRepresentation(app, &external));
            [identities addObject:CFBridgingRelease(external)];
            [kept addObject:obj];
        }
        if (kept.count != original.count) {
            require(description != nil, "Cannot preserve a missing ACL description.");
            if (!kept.count) {
                plan->empty++;
                printf("%s  WARNING: this list would have no trusted apps; approval may be needed\n",
                       label.UTF8String);
            }
            // An empty array trusts nobody. NULL would trust everybody.
            CHECK(SecACLSetContents(acl, (__bridge CFArrayRef)kept,
                                    (__bridge CFStringRef)description, prompt));
        }
        NSArray *auth = CFBridgingRelease(SecACLCopyAuthorizations(acl));
        require(auth != nil, "Cannot inspect ACL authorizations.");
        [snapshot addObject:@[[NSSet setWithArray:auth], description ?: NSNull.null,
                              @(prompt), original ? (id)identities : NSNull.null]];
    }
    return snapshot;
}

#ifndef ACL_TEST
static void processItem(SecKeychainItemRef item, NSString *label, BOOL apply, Counts *totals) {
    Counts plan = {0};
    SecAccessRef access = NULL;
    CHECK(SecKeychainItemCopyAccess(item, &access));
    NSCountedSet *expected = inspectAccess(access, label, &plan);
    totals->unknown += plan.unknown;
    if (plan.stale) {
        totals->items++;
        totals->stale += plan.stale;
        totals->empty += plan.empty;
        if (apply) {
            printf("Applying %s\n", label.UTF8String);
            CHECK(SecKeychainItemSetAccess(item, access));
            SecAccessRef fresh = NULL;
            CHECK(SecKeychainItemCopyAccess(item, &fresh));
            NSCountedSet *actual = inspectAccess(fresh, label, NULL);
            CFRelease(fresh);
            require([expected isEqualToSet:actual], "ACL read-back mismatch. Stop and inspect the last item.");
            printf("Verified %s\n", label.UTF8String);
        }
    }
    CFRelease(access);
}

int main(int argc, char **argv) {
    @autoreleasepool {
        require(argc == 3, "Use the shell wrapper.");
        BOOL apply = strcmp(argv[2], "1") == 0;
        setbuf(stdout, NULL);
        printf("%s generic and internet passwords in %s\n", apply ? "Applying to" : "Previewing", argv[1]);
        SecKeychainRef kc = NULL;
        CHECK(SecKeychainOpen(argv[1], &kc));
        Counts totals = {0};
        SecItemClass classes[] = {kSecGenericPasswordItemClass, kSecInternetPasswordItemClass};
        for (int i = 0; i < 2; i++) {
            SecKeychainSearchRef search = NULL;
            CHECK(SecKeychainSearchCreateFromAttributes(kc, classes[i], NULL, &search));
            unsigned index = 0;
            SecKeychainItemRef item = NULL;
            OSStatus rc;
            while ((rc = SecKeychainSearchCopyNext(search, &item)) == errSecSuccess) {
                @autoreleasepool {
                    NSString *label = [NSString stringWithFormat:@"%@ #%u", i ? @"internet" : @"generic", ++index];
                    if (!i) {
                        SecKeychainAttribute attr = {kSecServiceItemAttr, 0, NULL};
                        SecKeychainAttributeList attrs = {1, &attr};
                        CHECK(SecKeychainItemCopyContent(item, NULL, &attrs, NULL, NULL));
                        NSString *service = [[NSString alloc] initWithBytes:attr.data length:attr.length
                                                                  encoding:NSUTF8StringEncoding];
                        CHECK(SecKeychainItemFreeContent(&attrs, NULL));
                        if (service) label = [label stringByAppendingFormat:@" %@", quoted(service)];
                    }
                    processItem(item, label, apply, &totals);
                    CFRelease(item);
                }
            }
            require(rc == errSecItemNotFound, "Keychain enumeration failed.");
            CFRelease(search);
        }
        CFRelease(kc);
        printf("%s  stale references: %u  affected items: %u  lists losing all apps: %u  unknown statuses kept: %u\n",
               apply ? "Applied" : "Dry run", totals.stale, totals.items, totals.empty, totals.unknown);
    }
    return 0;
}
#endif
