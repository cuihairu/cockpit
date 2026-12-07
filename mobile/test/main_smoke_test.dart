import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'package:cockpit_mobile/main.dart' as app;

// The full main() path runApp's the whole tree, and real requests rely on flutter_test's
// HttpOverrides hijack to fail fast -- sharing a file with any other pumpWidget test causes
// cross-contamination (a leftover Ticker fires the elapsedInSeconds >= 0 assertion on the reset clock),
// so the runApp smoke case lives in its own file.

const _storageChannel =
    MethodChannel('plugins.it_nomads.com/flutter_secure_storage');
const _authChannel = MethodChannel('plugins.flutter.io/local_auth');

void _mockSecureStorage(Map<String, String> store) {
  TestWidgetsFlutterBinding.instance.defaultBinaryMessenger
      .setMockMethodCallHandler(_storageChannel, (call) async {
    switch (call.method) {
      case 'read':
        return store[call.arguments['key'] as String];
      case 'write':
        store[call.arguments['key'] as String] =
            call.arguments['value'] as String;
        return null;
      case 'delete':
        store.remove(call.arguments['key'] as String);
        return null;
      default:
        return null;
    }
  });
}

void _mockLocalAuth() {
  TestWidgetsFlutterBinding.instance.defaultBinaryMessenger
      .setMockMethodCallHandler(_authChannel, (call) async {
    switch (call.method) {
      case 'isDeviceSupported':
        return true;
      case 'getAvailableBiometrics':
        return <String>['fingerprint'];
      case 'authenticate':
        return true;
      default:
        return null;
    }
  });
}

void main() {
  tearDown(() {
    TestWidgetsFlutterBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(_storageChannel, null);
    TestWidgetsFlutterBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(_authChannel, null);
  });

  testWidgets('main()：真链路启动 → token 恢复登录 → 直接进主框架',
      (tester) async {
    SharedPreferences.setMockInitialValues(
        {'server_url': 'http://127.0.0.1:9', 'biometric_lock': false});
    _mockSecureStorage({'auth_token': 'jwt-9'});
    _mockLocalAuth();

    app.main();
    // settings loads async + bootstrap; the dashboard's real requests are hijacked to a 400 fast failure by flutter_test's
    // HttpOverrides so settle can converge (otherwise a zero-duration FakeTimer hangs at the tail)
    await tester.pump();
    await tester.pumpAndSettle(const Duration(milliseconds: 50));

    expect(find.byType(NavigationBar), findsOneWidget);
    expect(find.text('仪表盘'), findsOneWidget);
  });
}
