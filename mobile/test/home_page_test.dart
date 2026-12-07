import 'dart:convert';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:cockpit_mobile/api/client.dart';
import 'package:cockpit_mobile/api/endpoints.dart';
import 'package:cockpit_mobile/main.dart' as app;
import 'package:cockpit_mobile/pages/dashboard_page.dart';
import 'package:cockpit_mobile/pages/home_page.dart';
import 'package:cockpit_mobile/state/settings.dart';

class MockAdapter implements HttpClientAdapter {
  final responses = <String, List<ResponseBody>>{};

  void on(String method, String path, int status, Object? body) {
    responses.putIfAbsent('$method $path', () => []).add(
          ResponseBody.fromString(jsonEncode(body), status, headers: {
            Headers.contentTypeHeader: [Headers.jsonContentType],
          }),
        );
  }

  @override
  Future<ResponseBody> fetch(
      RequestOptions options,
      Stream<Uint8List>? requestStream,
      Future<void>? cancelFuture) async {
    final key = '${options.method} ${options.path}';
    final queue = responses[key];
    if (queue == null || queue.isEmpty) {
      return ResponseBody.fromString(
          jsonEncode({'error': 'no route: $key'}), 404,
          headers: {
            Headers.contentTypeHeader: [Headers.jsonContentType],
          });
    }
    return queue.removeAt(0);
  }

  @override
  void close({bool force = false}) {}
}

const _storageChannel =
    MethodChannel('plugins.it_nomads.com/flutter_secure_storage');
const _authChannel = MethodChannel('plugins.flutter.io/local_auth');

void main() {
  tearDown(() {
    TestWidgetsFlutterBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(_storageChannel, null);
    TestWidgetsFlutterBinding.instance.defaultBinaryMessenger
        .setMockMethodCallHandler(_authChannel, null);
  });

  testWidgets('HomePage：五 tab 框架渲染与切换', (tester) async {
    final a = MockAdapter()
      ..on('GET', '/api/agents', 200, <Object?>[])
      ..on('GET', '/api/alerts', 200, {'data': <Object?>[]})
      ..on('GET', '/api/status', 200, <String, dynamic>{})
      ..on('GET', '/api/resources/domains', 200, {'data': <Object?>[]})
      ..on('GET', '/api/resources/certificates', 200, {'data': <Object?>[]})
      ..on('GET', '/api/backups/configs', 200, {'configs': <Object?>[]})
      ..on('GET', '/api/backups/runs', 200, {'runs': <Object?>[]});
    final api = CockpitApi(ApiClient.forTest(
        Dio(BaseOptions(baseUrl: 'http://test'))..httpClientAdapter = a));

    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(() => _FakeSettings()),
        apiProvider.overrideWith((ref) async => api),
      ],
      child: MaterialApp(home: HomePage()), // not const: exercises the constructor line
    ));
    await tester.pumpAndSettle();

    expect(find.byType(NavigationBar), findsOneWidget);
    for (final label in ['仪表盘', '主机', '资源', '告警', '设置']) {
      expect(find.text(label), findsOneWidget);
    }
    // first screen is the dashboard layer (card details covered by dashboard-specific tests)
    expect(find.byType(DashboardPage), findsOneWidget);

    // switch to hosts tab: IndexedStack swaps layers, the list holding offline icons becomes visible
    await tester.tap(find.text('主机'));
    await tester.pumpAndSettle();
    expect(find.text('暂无已注册主机'), findsOneWidget);

    // switch to settings tab
    await tester.tap(find.text('设置'));
    await tester.pumpAndSettle();
    expect(find.text('Server'), findsOneWidget);

    // system back on a non-home tab: PopScope intercepts, returns to home tab without exiting
    await tester.state<NavigatorState>(find.byType(Navigator).first)
        .maybePop();
    await tester.pumpAndSettle();
    expect(
        tester.widget<NavigationBar>(find.byType(NavigationBar)).selectedIndex,
        0);
  });

  testWidgets('CockpitApp：apiProvider 错误 → 回到引导页', (tester) async {
    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(() => _FakeSettings()),
        apiProvider.overrideWith((ref) async => throw StateError('boom')),
      ],
      child: const app.CockpitApp(),
    ));
    await tester.pumpAndSettle();
    expect(find.text('连接 Cockpit Server'), findsOneWidget);
  });
}

class _FakeSettings extends SettingsNotifier {
  @override
  SettingsState build() =>
      const SettingsState(serverUrl: 'http://test', loaded: true);
}
