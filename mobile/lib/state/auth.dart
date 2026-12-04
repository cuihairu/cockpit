import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'settings.dart';

sealed class AuthState {
  const AuthState();
}

/// No server URL configured.
class AuthUnconfigured extends AuthState {
  const AuthUnconfigured();
}

/// Not signed in.
class AuthAnonymous extends AuthState {
  const AuthAnonymous();
}

/// Password accepted, awaiting the TOTP code.
class AuthTotpRequired extends AuthState {
  const AuthTotpRequired(this.tmpToken);

  final String tmpToken;
}

/// Signed in (token persisted).
class Authenticated extends AuthState {
  const Authenticated({required this.username, required this.role});

  final String username;
  final String role;
}

class AuthNotifier extends Notifier<AuthState> {
  @override
  AuthState build() => const AuthUnconfigured();

  /// Startup recovery: called once settings is ready; a local token means signed in,
  /// expiry is handled by the 401 interceptor refresh, and a failed refresh goes to signedOut.
  Future<void> bootstrap() async {
    final token = await ref.read(settingsProvider.notifier).readToken();
    final configured = ref.read(settingsProvider).configured;
    if (!configured) {
      state = const AuthUnconfigured();
    } else if (token != null && token.isNotEmpty) {
      state = const Authenticated(username: '', role: '');
    } else {
      state = const AuthAnonymous();
    }
  }

  Future<void> login(String username, String password) async {
    final api = await ref.read(apiProvider.future);
    final resp = await api.login(username, password);
    if (resp.requiresTotp) {
      state = AuthTotpRequired(resp.tmpToken ?? '');
      return;
    }
    await _complete(resp.token ?? '', resp.username, resp.role ?? '');
  }

  Future<void> verifyTotp(String code) async {
    final s = state;
    if (s is! AuthTotpRequired) return;
    final api = await ref.read(apiProvider.future);
    final resp = await api.verifyTotp(code, s.tmpToken);
    await _complete(resp.token, resp.username, resp.role);
  }

  Future<void> _complete(String token, String username, String role) async {
    final settings = ref.read(settingsProvider.notifier);
    await settings.saveToken(token);
    // Sync the refreshed token into the existing Dio interceptor chain, avoiding an API stack rebuild.
    final api = await ref.read(apiProvider.future);
    api.client.updateToken(token);
    state = Authenticated(username: username, role: role);
  }

  void cancelTotp() => state = const AuthAnonymous();

  Future<void> logout() async {
    await ref.read(settingsProvider.notifier).clearToken();
    state = const AuthAnonymous();
  }

  /// 401 interceptor callback: the token is fully invalid.
  void signedOut() => state = const AuthAnonymous();
}

final authProvider = NotifierProvider<AuthNotifier, AuthState>(AuthNotifier.new);
