import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:shared_preferences/shared_preferences.dart';

import 'package:cockpit_mobile/main.dart' as app;

// The runApp smoke case lives in its own file (reason in the header comment of main_smoke_test.dart).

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

  testWidgets('main()：生物识别锁开启 → LockGate 先行，验证后进主框架',
      (tester) async {
    SharedPreferences.setMockInitialValues(
        {'server_url': 'http://127.0.0.1:9', 'biometric_lock': true});
    _mockSecureStorage({'auth_token': 'jwt-9'});
    _mockLocalAuth();

    app.main();
    await tester.pump();
    await tester.pumpAndSettle(const Duration(milliseconds: 50));

    // LockGate's authenticate goes through the channel mock and returns true -> admitted into the main frame
    expect(find.byType(NavigationBar), findsOneWidget);
  });
}
