import Foundation
import LocalAuthentication

struct BiometricAvailability {
    let available: Bool
    let displayName: String
    let symbolName: String
    let unavailableReason: String?
}

enum BiometricAuthOutcome {
    case success
    case cancelled
    case failed(String)
}

enum BiometricAuthService {
    static func checkAvailability() -> BiometricAvailability {
        let context = LAContext()
        var error: NSError?
        let canEval = context.canEvaluatePolicy(.deviceOwnerAuthenticationWithBiometrics, error: &error)
        let (name, symbol): (String, String) = {
            switch context.biometryType {
            case .touchID:
                return ("Touch ID 指纹", "touchid")
            case .faceID:
                return ("Face ID", "faceid")
            case .opticID:
                return ("Optic ID", "opticid")
            default:
                return ("生物识别", "touchid")
            }
        }()
        if canEval {
            return BiometricAvailability(
                available: true,
                displayName: name,
                symbolName: symbol,
                unavailableReason: nil
            )
        }
        return BiometricAvailability(
            available: false,
            displayName: name,
            symbolName: symbol,
            unavailableReason: error?.localizedDescription ?? "当前设备未启用 Touch ID 或处于合盖状态"
        )
    }

    static func authenticate(reason: String) async -> BiometricAuthOutcome {
        let context = LAContext()
        context.localizedFallbackTitle = "改用专用密码"
        var err: NSError?
        guard context.canEvaluatePolicy(.deviceOwnerAuthenticationWithBiometrics, error: &err) else {
            return .failed(err?.localizedDescription ?? "当前设备不支持或未启用指纹解锁")
        }

        return await withCheckedContinuation { continuation in
            context.evaluatePolicy(.deviceOwnerAuthenticationWithBiometrics, localizedReason: reason) { success, evalErr in
                if success {
                    continuation.resume(returning: .success)
                    return
                }
                if let laErr = evalErr as? LAError {
                    switch laErr.code {
                    case .userCancel, .appCancel, .systemCancel, .userFallback:
                        continuation.resume(returning: .cancelled)
                        return
                    case .biometryLockout:
                        continuation.resume(returning: .failed("指纹尝试次数过多已暂时锁定，请使用专用安全密码解锁"))
                        return
                    default:
                        continuation.resume(returning: .failed(laErr.localizedDescription))
                        return
                    }
                }
                continuation.resume(returning: .failed(evalErr?.localizedDescription ?? "指纹验证未通过"))
            }
        }
    }
}
