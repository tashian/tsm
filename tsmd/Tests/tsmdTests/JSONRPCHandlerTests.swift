import XCTest
@testable import tsmd

final class JSONRPCHandlerTests: XCTestCase {
    var handler: JSONRPCHandler!
    var vault: Vault!
    var auth: MockAuth!
    var idleTracker: IdleTracker!

    let sid: pid_t = 5000

    override func setUp() {
        auth = MockAuth()
        vault = Vault(
            crypto: MockCrypto(),
            keychain: MockKeychain(),
            auth: auth,
            store: MockVaultStore(),
            accessLog: MockAccessLog()
        )
        idleTracker = IdleTracker(now: Date(timeIntervalSince1970: 1000))
        handler = JSONRPCHandler(vault: vault, idleTracker: idleTracker)
    }

    // MARK: - Idle bump

    func testHandleBumpsIdleTracker() async {
        let beforeBump = await idleTracker.lastActivityAt
        XCTAssertEqual(beforeBump, Date(timeIntervalSince1970: 1000))

        _ = await handler.handle(makeRequest(method: "vault.status"), sessionID: sid)

        let afterBump = await idleTracker.lastActivityAt
        XCTAssertGreaterThan(afterBump, beforeBump,
            "every RPC must bump lastActivityAt so the daemon's idle-quit timer doesn't fire under load")
    }

    func testHandleBumpsIdleTrackerEvenForUnknownMethods() async {
        _ = await handler.handle(makeRequest(method: "no.such.method"), sessionID: sid)
        let afterBump = await idleTracker.lastActivityAt
        XCTAssertGreaterThan(afterBump, Date(timeIntervalSince1970: 1000),
            "an unknown-method error response is still client activity")
    }

    private func makeRequest(method: String, params: [String: JSONValue]? = nil, id: Int = 1) -> JSONRPCRequest {
        JSONRPCRequest(jsonrpc: "2.0", method: method, params: params, id: .int(id))
    }

    // MARK: - Init + Status

    func testVaultInit() async {
        let resp = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        XCTAssertNotNil(resp.result)
        XCTAssertNil(resp.error)
    }

    func testVaultStatus() async {
        _ = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        let resp = await handler.handle(makeRequest(method: "vault.status"), sessionID: sid)
        guard case .object(let obj) = resp.result else {
            XCTFail("Expected object result"); return
        }
        XCTAssertEqual(obj["locked"], .bool(false))
    }

    // MARK: - auth.can_confirm

    func testAuthCanConfirmReportsBiometricAvailability() async {
        auth.canAuthenticateResult = true
        let yes = await handler.handle(makeRequest(method: "auth.can_confirm"), sessionID: sid)
        guard case .object(let obj) = yes.result else {
            XCTFail("Expected object result"); return
        }
        XCTAssertEqual(obj["can_confirm"], .bool(true))

        auth.canAuthenticateResult = false
        let no = await handler.handle(makeRequest(method: "auth.can_confirm"), sessionID: sid)
        guard case .object(let obj2) = no.result else {
            XCTFail("Expected object result"); return
        }
        XCTAssertEqual(obj2["can_confirm"], .bool(false),
            "auth.can_confirm must reflect the daemon's biometric presentability, not the caller's TTY")
    }

    // MARK: - Touch ID unavailable

    func testUnlockWhenTouchIDUnavailableReturnsAuthUnavailableWithReason() async {
        _ = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        await vault.lockAll()
        auth.unavailableReason = "Touch ID is not available in closed clamshell mode."

        let resp = await handler.handle(makeRequest(method: "vault.unlock"), sessionID: sid)

        XCTAssertEqual(resp.error?.code, RPCErrorCode.authUnavailable,
            "an unavailable sensor must not look like a failed or pending Touch ID check")
        XCTAssertEqual(resp.error?.message,
            "Touch ID is not available in closed clamshell mode.")
    }

    func testUnlockWhenTouchIDFailsStillReturnsAuthRequired() async {
        _ = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        await vault.lockAll()
        auth.shouldFail = true

        let resp = await handler.handle(makeRequest(method: "vault.unlock"), sessionID: sid)

        XCTAssertEqual(resp.error?.code, RPCErrorCode.authRequired)
    }

    // MARK: - CRUD

    func testVaultAddAndGet() async {
        _ = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        let addResp = await handler.handle(makeRequest(
            method: "vault.add",
            params: ["name": .string("key1"), "value": .string("secret"), "description": .string("test")]
        ), sessionID: sid)
        XCTAssertNil(addResp.error)

        let getResp = await handler.handle(makeRequest(
            method: "vault.get",
            params: ["name": .string("key1")]
        ), sessionID: sid)
        guard case .object(let obj) = getResp.result else {
            XCTFail("Expected object"); return
        }
        XCTAssertEqual(obj["value"], .string("secret"))
    }

    func testVaultList() async {
        _ = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        _ = await handler.handle(makeRequest(
            method: "vault.add",
            params: ["name": .string("k1"), "value": .string("v1"), "description": .string("d1")]
        ), sessionID: sid)
        let resp = await handler.handle(makeRequest(method: "vault.list"), sessionID: sid)
        guard case .array(let arr) = resp.result else {
            XCTFail("Expected array"); return
        }
        XCTAssertEqual(arr.count, 1)
    }

    func testVaultRemove() async {
        _ = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        _ = await handler.handle(makeRequest(
            method: "vault.add",
            params: ["name": .string("k1"), "value": .string("v1"), "description": .string("d1")]
        ), sessionID: sid)
        let resp = await handler.handle(makeRequest(
            method: "vault.remove",
            params: ["name": .string("k1")]
        ), sessionID: sid)
        XCTAssertNil(resp.error)

        let listResp = await handler.handle(makeRequest(method: "vault.list"), sessionID: sid)
        guard case .array(let arr) = listResp.result else {
            XCTFail("Expected array"); return
        }
        XCTAssertTrue(arr.isEmpty)
    }

    func testVaultEdit() async {
        _ = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        _ = await handler.handle(makeRequest(
            method: "vault.add",
            params: ["name": .string("k1"), "value": .string("old"), "description": .string("old desc")]
        ), sessionID: sid)
        let resp = await handler.handle(makeRequest(
            method: "vault.edit",
            params: ["name": .string("k1"), "value": .string("new"), "description": .string("new desc")]
        ), sessionID: sid)
        XCTAssertNil(resp.error)

        let getResp = await handler.handle(makeRequest(
            method: "vault.get", params: ["name": .string("k1")]
        ), sessionID: sid)
        guard case .object(let obj) = getResp.result else {
            XCTFail("Expected object"); return
        }
        XCTAssertEqual(obj["value"], .string("new"))
    }

    // MARK: - Lock / Unlock

    func testLockAndUnlock() async {
        _ = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        _ = await handler.handle(makeRequest(
            method: "vault.add",
            params: ["name": .string("k"), "value": .string("v"), "description": .string("d")]
        ), sessionID: sid)

        _ = await handler.handle(makeRequest(method: "vault.lock"), sessionID: sid)
        let statusResp = await handler.handle(makeRequest(method: "vault.status"), sessionID: sid)
        guard case .object(let locked) = statusResp.result else {
            XCTFail("Expected object"); return
        }
        XCTAssertEqual(locked["locked"], .bool(true))

        let getResp = await handler.handle(makeRequest(
            method: "vault.get", params: ["name": .string("k")]
        ), sessionID: sid)
        XCTAssertEqual(getResp.error?.code, RPCErrorCode.vaultLocked)

        _ = await handler.handle(makeRequest(method: "vault.unlock"), sessionID: sid)
        let getResp2 = await handler.handle(makeRequest(
            method: "vault.get", params: ["name": .string("k")]
        ), sessionID: sid)
        XCTAssertNil(getResp2.error)
    }

    // MARK: - Error cases

    func testMethodNotFound() async {
        let resp = await handler.handle(makeRequest(method: "nonexistent"), sessionID: sid)
        XCTAssertNotNil(resp.error)
    }

    func testGetMissingNameParam() async {
        _ = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        let resp = await handler.handle(makeRequest(method: "vault.get"), sessionID: sid)
        XCTAssertNotNil(resp.error)
        XCTAssertEqual(resp.error?.code, RPCErrorCode.invalidParams)
    }

    func testGetSecretNotFound() async {
        _ = await handler.handle(makeRequest(method: "vault.init"), sessionID: sid)
        let resp = await handler.handle(makeRequest(
            method: "vault.get", params: ["name": .string("nope")]
        ), sessionID: sid)
        XCTAssertEqual(resp.error?.code, RPCErrorCode.secretNotFound)
    }

    // MARK: - Capabilities + Shutdown

    func testDaemonCapabilities() async {
        let resp = await handler.handle(makeRequest(method: "daemon.capabilities"), sessionID: sid)
        guard case .object(let obj) = resp.result else {
            XCTFail("Expected object"); return
        }
        XCTAssertEqual(obj["protocol_version"], .int(1))
    }

    func testDaemonShutdownReturnsOk() async {
        let resp = await handler.handle(makeRequest(method: "daemon.shutdown"), sessionID: sid)
        XCTAssertNil(resp.error)
    }

    // MARK: - Session isolation

    func testHandlerThreadsSessionIDIntoVaultCalls() async throws {
        let vault = Vault(
            crypto: MockCrypto(),
            keychain: MockKeychain(),
            auth: MockAuth(),
            store: MockVaultStore(),
            accessLog: MockAccessLog()
        )
        let handler = JSONRPCHandler(vault: vault)
        let sid: pid_t = 4242

        let initReq = JSONRPCRequest(jsonrpc: "2.0", method: "vault.init", params: nil, id: .int(1))
        let initResp = await handler.handle(initReq, sessionID: sid)
        XCTAssertNil(initResp.error)

        let statusReq = JSONRPCRequest(jsonrpc: "2.0", method: "vault.status", params: nil, id: .int(2))
        let statusResp = await handler.handle(statusReq, sessionID: sid)
        if case .object(let obj) = statusResp.result, case .bool(let locked)? = obj["locked"] {
            XCTAssertFalse(locked)
        } else {
            XCTFail("expected locked field in status response")
        }

        let otherStatusResp = await handler.handle(statusReq, sessionID: 9999)
        if case .object(let obj) = otherStatusResp.result, case .bool(let locked)? = obj["locked"] {
            XCTAssertTrue(locked)
        } else {
            XCTFail("expected locked field in other-session status response")
        }
    }

    // MARK: - AWS

    func testAWSSessionNeedsNoVaultAndEndsWithLock() async {
        let handler = JSONRPCHandler(vault: vault, aws: AWSBroker(
            signer: MockAWSSigner(), accessLog: MockAccessLog(), startTime: { _ in 1 }))
        let f = AWSRequestFixture()
        let id: [String: JSONValue] = ["enrollment": .string("e1")]

        var r = await handler.handle(makeRequest(method: "aws.session.get", params: id), sessionID: sid)
        XCTAssertEqual(r.result, .object(["credentials": .null]))

        r = await handler.handle(makeRequest(method: "aws.sign", params: id.merging([
            "canonical_request": .string(f.canonical), "body": .string(f.body),
            "amz_date": .string(f.date), "region": .string(f.region),
            "key_blob": .string("QUJD")]) { $1 }), sessionID: sid)
        XCTAssertEqual(r.result, .object(["signature": .string("ab01")]))

        let end = Int(Date().timeIntervalSince1970) + 3600
        r = await handler.handle(makeRequest(method: "aws.session.put", params: id.merging([
            "credentials": .string("creds"), "expires_at": .int(end)]) { $1 }), sessionID: sid)
        XCTAssertNil(r.error)
        r = await handler.handle(makeRequest(method: "aws.session.status", params: id), sessionID: sid)
        XCTAssertEqual(r.result, .object(["expires_at": .int(end)]))

        await vault.lockAll()   // screen lock and sleep
        r = await handler.handle(makeRequest(method: "aws.session.get", params: id), sessionID: sid)
        XCTAssertEqual(r.result, .object(["credentials": .string("creds")]))

        _ = await handler.handle(makeRequest(method: "vault.lock"), sessionID: sid)   // tsm lock
        r = await handler.handle(makeRequest(method: "aws.session.get", params: id), sessionID: sid)
        XCTAssertEqual(r.result, .object(["credentials": .null]))
        XCTAssertFalse(auth.authenticateCalled)
    }
}
