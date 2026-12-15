// SpareMill's entry point for Sparkle's pinned command-line driver.
// The host polls on its own schedule and supplies a temporary feed URL on stdin.
#import <AppKit/AppKit.h>
#import <Sparkle/Sparkle.h>
#import "SPUCommandLineDriver.h"
#include <libproc.h>
#include <limits.h>
#include <unistd.h>

static NSURL *readFeed(void) {
    char line[4097];
    if (fgets(line, sizeof(line), stdin) == NULL) return nil;
    char *end = strchr(line, '\n');
    if (end == NULL) return nil;
    *end = '\0';
    NSString *value = [NSString stringWithUTF8String:line];
    if (value == nil) return nil;
    NSURLComponents *url = [NSURLComponents componentsWithString:value];
    BOOL loopback = [url.host isEqual:@"127.0.0.1"] || [url.host isEqual:@"localhost"] ||
                    [url.host isEqual:@"[::1]"] || [url.host isEqual:@"::1"];
    if (url.host.length == 0 || url.user != nil || url.password != nil || url.fragment != nil ||
        !([url.scheme isEqual:@"https"] || (loopback && [url.scheme isEqual:@"http"]))) return nil;
    return url.URL;
}

static NSString *processPath(pid_t pid) {
    char path[PROC_PIDPATHINFO_MAXSIZE];
    if (pid <= 1 || proc_pidpath(pid, path, sizeof(path)) <= 0) return nil;
    return [NSURL fileURLWithFileSystemRepresentation:path isDirectory:NO relativeToURL:nil].URLByResolvingSymlinksInPath.path;
}

static BOOL parentIsRunningHost(NSBundle *host, pid_t bridge) {
    NSString *identifier = host.bundleIdentifier;
    NSString *role;
    if ([identifier isEqual:@"dev.local-ci.runner"]) role = @"runner";
    else if ([identifier isEqual:@"dev.local-ci.coordinator"]) role = @"coordinator";
    else return NO;
    NSString *path = host.bundleURL.URLByResolvingSymlinksInPath.path;
    NSString *desktop = host.executableURL.URLByResolvingSymlinksInPath.path;
    NSString *backend = [path stringByAppendingPathComponent:[@"Contents/MacOS/sparemill-" stringByAppendingString:role]];
    pid_t parent = getppid();
    pid_t requiredHost = parent;
    // The role service may predate Finder. Verify the live bridge on its private
    // Unix socket is the same bundled executable and is a child of the actual
    // Launch Services app. Merely finding a running app with the same ID would
    // let a service from a different installation or data directory stage.
    if (![processPath(parent) isEqual:desktop]) {
        if (![processPath(parent) isEqual:backend] || ![processPath(bridge) isEqual:backend]) return NO;
        struct proc_bsdinfo info = {0};
        if (proc_pidinfo(bridge, PROC_PIDTBSDINFO, 0, &info, sizeof(info)) != sizeof(info)) return NO;
        requiredHost = (pid_t)info.pbi_ppid;
    }
    for (NSRunningApplication *app in [NSRunningApplication runningApplicationsWithBundleIdentifier:identifier]) {
        if (app.processIdentifier == requiredHost && !app.terminated &&
            [app.executableURL.URLByResolvingSymlinksInPath.path isEqual:desktop] &&
            [app.bundleURL.URLByResolvingSymlinksInPath.path isEqual:path]) return YES;
    }
    return NO;
}

int main(int argc, const char *argv[]) {
    @autoreleasepool {
        NSArray<NSString *> *args = NSProcessInfo.processInfo.arguments;
        if (argc < 3) return EXIT_FAILURE;
        NSString *path = args.lastObject;
        NSBundle *host = [NSBundle bundleWithPath:path];
        NSURL *helper = NSBundle.mainBundle.bundleURL;
        // Update only the containing SpareMill app.
        NSURL *owner = helper.URLByDeletingLastPathComponent.URLByDeletingLastPathComponent.URLByDeletingLastPathComponent;
        if (host == nil || ![owner.URLByResolvingSymlinksInPath.path isEqual:host.bundleURL.URLByResolvingSymlinksInPath.path]) return EXIT_FAILURE;

        NSArray *options = [args subarrayWithRange:NSMakeRange(1, args.count - 2)];
        BOOL probe = [options containsObject:@"--probe"];
        BOOL interactive = [options containsObject:@"--interactive"];
        BOOL defer = [options containsObject:@"--defer-install"];
        BOOL immediate = [options containsObject:@"--check-immediately"];
        NSUInteger feedArg = [options indexOfObject:@"--feed-url"];
        if (feedArg == NSNotFound || feedArg + 1 >= options.count || ![options[feedArg + 1] isEqual:@"-"] ||
            (probe ? (interactive || defer || immediate) : (!defer || !immediate))) return EXIT_FAILURE;

        NSURL *feed = readFeed();
        if (feed == nil) return EXIT_FAILURE;
        // Sparkle may immediately replace a host it cannot find in Launch Services,
        // e.g. when invoked directly from Terminal. Wait for a normal Finder launch.
        NSUInteger peerArg = [options indexOfObject:@"--desktop-peer"];
        NSInteger peer = peerArg != NSNotFound && peerArg + 1 < options.count ? [options[peerArg + 1] integerValue] : 0;
        if (!probe && !parentIsRunningHost(host, peer > 1 && peer <= INT_MAX ? (pid_t)peer : 0)) return 9;
        SPUCommandLineDriver *driver = [[SPUCommandLineDriver alloc]
            initWithUpdateBundlePath:path applicationBundlePath:nil allowedChannels:[NSSet set]
            customFeedURL:feed.absoluteString userAgentName:@"SpareMill" updatePermissionResponse:nil
            deferInstallation:YES interactiveInstallation:interactive allowMajorUpgrades:NO verbose:NO];
        if (driver == nil) return EXIT_FAILURE;
        if (probe) [driver probeForUpdates]; else [driver runAndCheckForUpdatesNow:YES];
        [[NSRunLoop currentRunLoop] run];
    }
    return EXIT_SUCCESS;
}
