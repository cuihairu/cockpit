import 'dart:convert';
import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:cockpit_mobile/api/client.dart';
import 'package:cockpit_mobile/api/endpoints.dart';
import 'package:cockpit_mobile/models/models.dart';
import 'package:cockpit_mobile/pages/audit_page.dart';
import 'package:cockpit_mobile/state/settings.dart';

/// Reuses the client_test approach: sequential response mock, page goes through the real parse path.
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
    final queue = responses['${options.method} ${options.path}'];
    if (queue == null || queue.isEmpty) {
      return ResponseBody.fromString(
          jsonEncode({'error': 'no route'}), 404,
          headers: {
            Headers.contentTypeHeader: [Headers.jsonContentType],
          });
    }
    return queue.removeAt(0);
  }

  @override
  void close({bool force = false}) {}
}

AuditLog _log(int id) => AuditLog(
      id: id,
      userId: 'u-1',
      username: 'admin',
      action: 'action-$id',
      resource: 'agent',
      resourceId: '$id',
      details: '',
      ip: '192.168.1.5',
      status: 'success',
      createdAt: '2026-09-22T03:00:00Z',
    );

Map<String, dynamic> _page(int total, List<AuditLog> logs) => {
      'data': logs
          .map((l) => {
                'id': l.id,
                'user_id': l.userId,
                'username': l.username,
                'action': l.action,
                'resource': l.resource,
                'resource_id': l.resourceId,
                'details': l.details,
                'ip': l.ip,
                'status': l.status,
                'created_at': l.createdAt,
              })
          .toList(),
      'pagination': {'total': total},
    };

void main() {
  testWidgets('审计页：下拉刷新重拉第一页', (tester) async {
    // first screen [1,2] -> hasMore prefetch appends [3] -> pull refresh reset swaps to [3] alone
    final adapter = MockAdapter()
      ..on('GET', '/api/admin/audit/logs', 200,
          _page(3, [_log(1), _log(2)]))
      ..on('GET', '/api/admin/audit/logs', 200, _page(3, [_log(3)]))
      // first page pulled back by reset fills total=2 exactly, avoiding an infinite hasMore prefetch loop
      ..on('GET', '/api/admin/audit/logs', 200, _page(2, [_log(2), _log(3)]));
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    final api = CockpitApi(ApiClient.forTest(dio));

    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(() => _FakeSettings()),
        apiProvider.overrideWith((ref) async => api),
      ],
      // AlwaysScrollable: RefreshIndicator can pull down even when data is under one screen
      child: MaterialApp(
        scrollBehavior: const MaterialScrollBehavior()
            .copyWith(physics: const AlwaysScrollableScrollPhysics()),
        home: const AuditPage(),
      ),
    ));
    // settle first screen + hasMore prefetch, list becomes [1,2,3]
    await tester.pumpAndSettle();
    await tester.pumpAndSettle();
    expect(find.textContaining('admin · action-1'), findsOneWidget);

    await tester.fling(
        find.byType(Scrollable).first, const Offset(0, 400), 1200);
    await tester.pumpAndSettle();

    // refetch first page after reset: old list replaced wholesale
    expect(find.textContaining('admin · action-1'), findsNothing);
    expect(find.textContaining('admin · action-3'), findsOneWidget);
  });


  testWidgets('审计页：首屏渲染 + 滚动加载更多', (tester) async {
    final adapter = MockAdapter()
      ..on('GET', '/api/admin/audit/logs', 200,
          _page(3, [_log(1), _log(2)]))
      ..on('GET', '/api/admin/audit/logs', 200, _page(3, [_log(3)]));

    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    final api = CockpitApi(ApiClient.forTest(dio));

    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(() => _FakeSettings()),
        apiProvider.overrideWith((ref) async => api),
      ],
      child: const MaterialApp(home: AuditPage()),
    ));
    await tester.pumpAndSettle();

    // first screen under one viewport (2 items < total 3), placeholder item enters cacheExtent,
    // post-frame auto prefetches the next page -- after pumpAndSettle total should be filled.
    await tester.pumpAndSettle();

    expect(find.text('admin · action-1'), findsOneWidget);
    expect(find.text('admin · action-2'), findsOneWidget);
    expect(find.text('admin · action-3'), findsOneWidget);
    // total=3 fully fetched, no more loading placeholder appended
    expect(find.byType(CircularProgressIndicator), findsNothing);
  });

  testWidgets('审计页：失败行红标呈现', (tester) async {
    final adapter = MockAdapter()
      ..on('GET', '/api/admin/audit/logs', 200, {
        'data': [
          {
            'id': 9,
            'user_id': 'u-1',
            'username': 'admin',
            'action': 'login',
            'resource': 'session',
            'resource_id': '',
            'details': '',
            'ip': '192.168.1.5',
            'status': 'denied',
            'created_at': '2026-09-22T03:00:00Z',
          }
        ],
        'pagination': {'total': 1},
      });

    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    final api = CockpitApi(ApiClient.forTest(dio));

    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(() => _FakeSettings()),
        apiProvider.overrideWith((ref) async => api),
      ],
      child: const MaterialApp(home: AuditPage()),
    ));
    await tester.pumpAndSettle();

    expect(find.byIcon(Icons.error_outline), findsOneWidget);
    expect(find.text('admin · login'), findsOneWidget);
  });

  testWidgets('审计页：加载失败占位', (tester) async {
    final adapter = MockAdapter(); // 404
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    final api = CockpitApi(ApiClient.forTest(dio));

    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(() => _FakeSettings()),
        apiProvider.overrideWith((ref) async => api),
      ],
      child: const MaterialApp(home: AuditPage()),
    ));
    await tester.pumpAndSettle();

    expect(find.textContaining('加载失败'), findsOneWidget);
  });

  testWidgets('审计页：空记录占位', (tester) async {
    final adapter = MockAdapter()
      ..on('GET', '/api/admin/audit/logs', 200,
          _page(0, <AuditLog>[]));
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    final api = CockpitApi(ApiClient.forTest(dio));

    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(() => _FakeSettings()),
        apiProvider.overrideWith((ref) async => api),
      ],
      child: const MaterialApp(home: AuditPage()),
    ));
    await tester.pumpAndSettle();

    expect(find.text('暂无审计记录'), findsOneWidget);
  });
}

class _FakeSettings extends SettingsNotifier {
  @override
  SettingsState build() =>
      const SettingsState(serverUrl: 'http://test', loaded: true);
}
