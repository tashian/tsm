import Foundation

actor JSONRPCHandler {
    let vault: Vault
    let aws: AWSBroker
    let idleTracker: IdleTracker

    init(vault: Vault, aws: AWSBroker = AWSBroker(), idleTracker: IdleTracker = IdleTracker()) {
        self.vault = vault
        self.aws = aws
        self.idleTracker = idleTracker
    }

    func handle(_ request: JSONRPCRequest, sessionID: pid_t,
                peer: PeerInfo = .unknown, approvals: ApprovalSet = ApprovalSet()) async -> JSONRPCResponse {
        await idleTracker.bump()
        do {
            let result = try await dispatch(request, sessionID: sessionID, peer: peer, approvals: approvals)
            return JSONRPCResponse(result: result, id: request.id)
        } catch let error as VaultError {
            return JSONRPCResponse(error: mapVaultError(error), id: request.id)
        } catch let error as AWSError {
            return JSONRPCResponse(error: mapAWSError(error), id: request.id)
        } catch let error as CryptoError {
            return JSONRPCResponse(
                error: JSONRPCError(code: RPCErrorCode.internalError, message: "\(error)"),
                id: request.id
            )
        } catch {
            return JSONRPCResponse(
                error: JSONRPCError(code: RPCErrorCode.internalError, message: error.localizedDescription),
                id: request.id
            )
        }
    }

    private func dispatch(_ req: JSONRPCRequest, sessionID: pid_t,
                          peer: PeerInfo, approvals: ApprovalSet) async throws -> JSONValue {
        switch req.method {
        case "vault.init":
            let passphrase = req.stringParam("recovery_passphrase")
            try await vault.initialize(recoveryPassphrase: passphrase, sessionID: sessionID)
            return .object(["ok": .bool(true)])

        case "vault.unlock":
            let passphrase = req.stringParam("passphrase")
            try await vault.unlock(passphrase: passphrase, sessionID: sessionID, peer: peer, approvals: approvals)
            let status = await vault.status(sessionID: sessionID)
            var resp: [String: JSONValue] = ["ok": .bool(true)]
            if let ttl = status.ttlRemainingSeconds {
                resp["ttl_remaining_seconds"] = .int(ttl)
            }
            return .object(resp)

        case "vault.lock":
            await vault.lock(sessionID: sessionID)
            await aws.lock(sessionID: sessionID)
            return .object(["ok": .bool(true)])

        case "vault.status":
            let status = await vault.status(sessionID: sessionID)
            return encodeToJSONValue(status)

        case "vault.list":
            let secrets = try await vault.list(sessionID: sessionID)
            return encodeToJSONValue(secrets)

        case "vault.get":
            guard let name = req.stringParam("name") else {
                throw VaultError.invalidName("Missing 'name' parameter")
            }
            let secret = try await vault.get(name: name, sessionID: sessionID, peer: peer, approvals: approvals)
            return .object(["name": .string(secret.name), "value": .string(secret.value)])

        case "vault.add":
            guard let name = req.stringParam("name"),
                  let value = req.stringParam("value") else {
                throw VaultError.invalidName("Missing 'name' or 'value' parameter")
            }
            let displayName = req.stringParam("display_name") ?? ""
            let description = req.stringParam("description") ?? ""
            let confirm = req.param("confirm")?.boolValue ?? false
            let tags: [String] = {
                if case .array(let arr) = req.param("tags") {
                    return arr.compactMap { $0.stringValue }
                }
                return []
            }()
            try await vault.add(name: name, displayName: displayName, value: value,
                               description: description, confirm: confirm, tags: tags,
                               sessionID: sessionID, peer: peer)
            return .object(["ok": .bool(true)])

        case "vault.remove":
            guard let name = req.stringParam("name") else {
                throw VaultError.invalidName("Missing 'name' parameter")
            }
            try await vault.remove(name: name, sessionID: sessionID, peer: peer)
            return .object(["ok": .bool(true)])

        case "vault.edit":
            guard let name = req.stringParam("name") else {
                throw VaultError.invalidName("Missing 'name' parameter")
            }
            try await vault.edit(
                name: name,
                displayName: req.stringParam("display_name"),
                value: req.stringParam("value"),
                description: req.stringParam("description"),
                confirm: req.param("confirm")?.boolValue,
                tags: {
                    if case .array(let arr) = req.param("tags") {
                        return arr.compactMap { $0.stringValue }
                    }
                    return nil
                }(),
                sessionID: sessionID,
                peer: peer
            )
            return .object(["ok": .bool(true)])

        case "vault.config.get":
            let cfg = try await vault.getConfig(sessionID: sessionID)
            return .object(["ttl_seconds": .int(cfg.ttlSeconds)])

        case "vault.config.set":
            guard let ttl = req.param("ttl_seconds")?.intValue else {
                throw VaultError.invalidConfig("Missing or non-integer 'ttl_seconds' parameter")
            }
            let cfg = try await vault.setConfig(ttlSeconds: ttl, sessionID: sessionID)
            return .object(["ttl_seconds": .int(cfg.ttlSeconds)])

        case "vault.reset":
            // sessionID intentionally omitted: reset is gated by Touch ID
            // alone and must remain reachable while the vault is locked, so
            // a user with a forgotten passphrase can recover.
            try await vault.reset(peer: peer)
            await aws.lockAll()
            return .object(["ok": .bool(true)])

        case "aws.key.create":
            let key = try await aws.createKey()
            return .object(["key_blob": .string(key.blob.base64EncodedString()),
                            "public_key": .string(key.publicKeyDER.base64EncodedString())])

        case "aws.sign":
            guard let canonical = req.stringParam("canonical_request"),
                  let body = req.stringParam("body"),
                  let date = req.stringParam("amz_date"),
                  let region = req.stringParam("region"),
                  let blob = req.stringParam("key_blob").flatMap({ Data(base64Encoded: $0) }) else {
                throw AWSError.invalidRequest("Missing or malformed 'aws.sign' parameter")
            }
            let signing = try AWSSigningRequest(canonicalRequest: canonical, body: body,
                                                amzDate: date, region: region)
            let signature = try await aws.sign(signing, keyBlob: blob, enrollment: try enrollment(req),
                                               sessionID: sessionID, peer: peer)
            return .object(["signature": .string(signature.map { String(format: "%02x", $0) }.joined())])

        case "aws.session.put":
            guard let credentials = req.stringParam("credentials"),
                  let expires = req.param("expires_at")?.intValue else {
                throw AWSError.invalidRequest("Missing 'credentials' or 'expires_at' parameter")
            }
            try await aws.store(credentials, expiresAt: Date(timeIntervalSince1970: Double(expires)),
                                enrollment: try enrollment(req), sessionID: sessionID)
            return .object(["ok": .bool(true)])

        case "aws.session.get":
            let found = await aws.credentials(enrollment: try enrollment(req), sessionID: sessionID, peer: peer)
            return .object(["credentials": found.map { .string($0) } ?? .null])

        case "aws.session.status":
            let end = await aws.expiration(enrollment: try enrollment(req), sessionID: sessionID)
            return .object(["expires_at": end.map { .int(Int($0.timeIntervalSince1970)) } ?? .null])

        case "auth.can_confirm":
            return .object(["can_confirm": .bool(await vault.canConfirm())])

        case "daemon.capabilities":
            let caps = await vault.capabilities()
            return encodeToJSONValue(caps)

        case "daemon.shutdown":
            return .object(["ok": .bool(true)])

        default:
            throw JSONRPCHandlerError.methodNotFound(req.method)
        }
    }

    /// The CLI's id for one enrollment: a hash of its ARNs and certificate.
    private func enrollment(_ req: JSONRPCRequest) throws -> String {
        guard let id = req.stringParam("enrollment"), !id.isEmpty else {
            throw AWSError.invalidRequest("Missing 'enrollment' parameter")
        }
        return id
    }

    private func mapAWSError(_ error: AWSError) -> JSONRPCError {
        switch error {
        case .invalidRequest(let msg):
            return JSONRPCError(code: RPCErrorCode.invalidParams, message: msg)
        case .keyUnusable(let msg):
            return JSONRPCError(code: RPCErrorCode.awsKeyUnusable, message: msg)
        case .notApproved:
            return JSONRPCError(code: RPCErrorCode.authRequired, message: "Authentication required",
                                data: ["auth_method": .string("touchid")])
        }
    }

    private func mapVaultError(_ error: VaultError) -> JSONRPCError {
        switch error {
        case .locked:
            return JSONRPCError(
                code: RPCErrorCode.vaultLocked,
                message: "Vault is locked",
                data: ["auth_method": .string("touchid")]
            )
        case .authRequired, .authFailed:
            return JSONRPCError(
                code: RPCErrorCode.authRequired,
                message: "Authentication required",
                data: ["auth_method": .string("touchid")]
            )
        case .authUnavailable(let reason):
            return JSONRPCError(
                code: RPCErrorCode.authUnavailable,
                message: reason,
                data: ["auth_method": .string("touchid")]
            )
        case .secretNotFound(let name):
            return JSONRPCError(
                code: RPCErrorCode.secretNotFound,
                message: "Secret not found: \(name)"
            )
        case .notInitialized:
            return JSONRPCError(
                code: RPCErrorCode.vaultLocked,
                message: "Vault not initialized. Run 'tsm init'."
            )
        case .alreadyInitialized:
            return JSONRPCError(
                code: RPCErrorCode.internalError,
                message: "Vault already initialized"
            )
        case .secretAlreadyExists(let name):
            return JSONRPCError(
                code: RPCErrorCode.invalidParams,
                message: "Secret already exists: \(name)"
            )
        case .invalidName(let msg):
            return JSONRPCError(
                code: RPCErrorCode.invalidParams,
                message: msg
            )
        case .invalidConfig(let msg):
            return JSONRPCError(
                code: RPCErrorCode.invalidParams,
                message: msg
            )
        }
    }

    private func encodeToJSONValue<T: Encodable>(_ value: T) -> JSONValue {
        let encoder = JSONEncoder()
        encoder.dateEncodingStrategy = .iso8601
        guard let data = try? encoder.encode(value),
              let jsonValue = try? JSONDecoder().decode(JSONValue.self, from: data) else {
            return .null
        }
        return jsonValue
    }
}

enum JSONRPCHandlerError: Error {
    case methodNotFound(String)
}
