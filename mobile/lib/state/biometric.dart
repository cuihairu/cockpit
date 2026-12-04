import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:local_auth/local_auth.dart';

/// Biometric abstraction: replaceable in test environments (no platform channel).
abstract class BiometricAuth {
  Future<bool> isSupported();
  Future<bool> authenticate(String reason);
}

class LocalAuthBiometric implements BiometricAuth {
  final LocalAuthentication _la = LocalAuthentication();

  @override
  Future<bool> isSupported() async {
    // Both conditions must hold to count as available: the device has secure hardware/enrollment (android gated fingerprint, Face ID)
    if (!await _la.isDeviceSupported()) return false;
    return _la.canCheckBiometrics;
  }

  @override
  Future<bool> authenticate(String reason) => _la.authenticate(
        localizedReason: reason,
        biometricOnly: true, // no fallback to the device PIN — the lock semantics are biometric
        persistAcrossBackgrounding: true, // switching away mid-auth and coming back does not interrupt the flow
      );
}

/// Global singleton instance; widget tests override it with a fake implementation.
final biometricProvider = Provider<BiometricAuth>((ref) => LocalAuthBiometric());
