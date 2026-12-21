// SPDX-License-Identifier: GPL-3.0-or-later
// Copyright 2026 Agenxy

// This check MUST precede constructing SMAppService, even for status: macOS
// updates the bundle location from the caller's audit token on a read (#869).
// The per-identity receipt makes throwaway native fixtures independent of the
// production record. It is installation intent, not a same-account security
// boundary: processes of this uid already have authority over this device.
func requireNativeServiceOwner() throws {
    guard let identity = Bundle.main.bundleIdentifier else {
        throw NSError(domain: "DibsServiceOwner", code: 1,
                      userInfo: [NSLocalizedDescriptionKey: "service owner is unknown; run dibs configure --service from the intended installed copy"])
    }
    // A test's redirected HOME must not manufacture a production owner. The
    // production receipt belongs to the logged-in OS account, not its shell.
    let home: String
    if identity == "org.agenxy.dibs", let account = getpwuid(getuid()) {
        home = String(cString: account.pointee.pw_dir)
    } else if identity != "org.agenxy.dibs",
              let fixtureHome = ProcessInfo.processInfo.environment["HOME"], !fixtureHome.isEmpty {
        home = fixtureHome
    } else {
        throw NSError(domain: "DibsServiceOwner", code: 1,
                      userInfo: [NSLocalizedDescriptionKey: "cannot locate the service owner's account"])
    }
    let receipt = URL(fileURLWithPath: home).appendingPathComponent("Library/Application Support")
        .appendingPathComponent(identity).appendingPathComponent("service-owner.json")
    let attributes = try FileManager.default.attributesOfItem(atPath: receipt.path)
    guard attributes[.type] as? FileAttributeType == .typeRegular,
          let mode = attributes[.posixPermissions] as? NSNumber, mode.intValue & 0o077 == 0,
          let size = attributes[.size] as? NSNumber, size.intValue <= 65536 else {
        throw NSError(domain: "DibsServiceOwner", code: 2,
                      userInfo: [NSLocalizedDescriptionKey: "service owner receipt must be private and regular"])
    }
    let object = try JSONSerialization.jsonObject(with: Data(contentsOf: receipt)) as? [String: Any]
    guard object?["version"] as? Int == 1, let selected = object?["app"] as? String,
          selected == Bundle.main.bundleURL.resolvingSymlinksInPath().standardizedFileURL.path else {
        throw NSError(domain: "DibsServiceOwner", code: 3,
                      userInfo: [NSLocalizedDescriptionKey: "this bundle is not the selected installed service owner; run dibs configure --service from the intended installed copy; no ServiceManagement call was made"])
    }
}

// The synchronous unregister API returns before the old process is reaped.
// Apple's completion contract is the boundary at which re-registration is
// safe. Bound this short-lived helper's wait inside the CLI's ten-second call.
@available(macOS 13.0, *)
func unregisterNativeService(_ service: SMAppService) throws {
    let result = NativeServiceRemovalResult()
    service.unregister(completionHandler: { error in result.complete(error) })
    guard result.done.wait(timeout: .now() + 8) == .success else {
        throw NSError(domain: "DibsServiceOwner", code: 4,
                      userInfo: [NSLocalizedDescriptionKey: "service unregister completion is unknown after eight seconds; run dibs doctor before retrying configure --service"])
    }
    if let error = result.failure() { throw error }
}

final class NativeServiceRemovalResult: @unchecked Sendable {
    let done = DispatchSemaphore(value: 0)
    private let lock = NSLock()
    private var error: Error?
    func complete(_ error: Error?) {
        lock.lock()
        self.error = error
        lock.unlock()
        done.signal()
    }
    func failure() -> Error? {
        lock.lock()
        defer { lock.unlock() }
        return error
    }
}
