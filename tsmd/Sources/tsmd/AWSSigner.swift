import Foundation
import CryptoKit
import LocalAuthentication

struct AWSKey: Sendable {
    /// The Secure Enclave's encrypted form of the key. Only this Mac's
    /// Secure Enclave can use it, and only after Touch ID. Not a secret.
    let blob: Data
    let publicKeyDER: Data
}

protocol AWSSigner: Sendable {
    func createKey() throws -> AWSKey
    /// Shows one Touch ID dialog, then returns a DER ECDSA-SHA256 signature.
    func sign(_ message: Data, keyBlob: Data, reason: String) async throws -> Data
}

/// Keys that need a currently enrolled fingerprint for each signature. The
/// Secure Enclave enforces this, not the daemon. CryptoKit returns the key as
/// a blob in place of a Keychain item, so it needs no keychain-access-groups
/// entitlement and works with an ad-hoc signature.
struct SecureEnclaveSigner: AWSSigner {
    func createKey() throws -> AWSKey {
        guard SecureEnclave.isAvailable else {
            throw AWSError.keyUnusable("This Mac has no Secure Enclave.")
        }
        try Self.requireTouchID(LAContext())
        var error: Unmanaged<CFError>?
        guard let access = SecAccessControlCreateWithFlags(
            nil, kSecAttrAccessibleWhenUnlockedThisDeviceOnly,
            [.privateKeyUsage, .biometryCurrentSet], &error
        ) else {
            throw AWSError.keyUnusable("Cannot create the key's access control.")
        }
        let key = try SecureEnclave.P256.Signing.PrivateKey(accessControl: access)
        return AWSKey(blob: key.dataRepresentation, publicKeyDER: key.publicKey.derRepresentation)
    }

    func sign(_ message: Data, keyBlob: Data, reason: String) async throws -> Data {
        // signature(for:) blocks until the user answers the dialog. Keep it
        // off the cooperative thread pool.
        try await withCheckedThrowingContinuation { continuation in
            DispatchQueue.global(qos: .userInitiated).async {
                continuation.resume(with: Result {
                    let context = LAContext()
                    try Self.requireTouchID(context)
                    context.localizedReason = reason
                    do {
                        let key = try SecureEnclave.P256.Signing.PrivateKey(
                            dataRepresentation: keyBlob, authenticationContext: context)
                        return try key.signature(for: message).derRepresentation
                    } catch {
                        throw Self.map(error as NSError)
                    }
                })
            }
        }
    }

    private static func requireTouchID(_ context: LAContext) throws {
        var error: NSError?
        guard context.canEvaluatePolicy(.deviceOwnerAuthenticationWithBiometrics, error: &error) else {
            throw VaultError.authUnavailable(TouchIDAuth.unavailableReason(error))
        }
    }

    /// A LocalAuthentication error, at any depth, means that the user or the
    /// system stopped the dialog. All others mean that the key does not work,
    /// for example because the set of fingerprints changed.
    static func map(_ error: NSError) -> Error {
        var current: NSError? = error
        while let e = current {
            if e.domain == LAErrorDomain { return VaultError.authFailed }
            current = e.userInfo[NSUnderlyingErrorKey] as? NSError
        }
        return AWSError.keyUnusable(
            "The Secure Enclave could not use the AWS key (\(error.domain) \(error.code)). "
                + "Adding or removing a fingerprint makes the key unusable.")
    }
}
