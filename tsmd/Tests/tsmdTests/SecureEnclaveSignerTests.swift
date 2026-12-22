import XCTest
import LocalAuthentication
@testable import tsmd

final class SecureEnclaveSignerTests: XCTestCase {
    func testCancelledDialogIsAuthFailed() {
        let cancel = NSError(domain: LAErrorDomain, code: LAError.userCancel.rawValue)
        let wrapped = NSError(domain: "CryptoTokenKit", code: -4, userInfo: [NSUnderlyingErrorKey: cancel])
        XCTAssertEqual(SecureEnclaveSigner.map(cancel) as? VaultError, .authFailed)
        XCTAssertEqual(SecureEnclaveSigner.map(wrapped) as? VaultError, .authFailed)
    }

    func testOtherErrorsMeanTheKeyIsUnusable() {
        let e = SecureEnclaveSigner.map(NSError(domain: "CryptoTokenKit", code: -3))
        guard case .keyUnusable(let msg)? = e as? AWSError else { return XCTFail("\(e)") }
        XCTAssertTrue(msg.contains("fingerprint"))
    }
}
