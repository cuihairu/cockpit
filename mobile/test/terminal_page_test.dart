import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:flutter_test/flutter_test.dart';
import 'package:xterm/xterm.dart';

import 'package:cockpit_mobile/api/client.dart';
import 'package:cockpit_mobile/api/endpoints.dart';
import 'package:cockpit_mobile/models/models.dart';
import 'package:cockpit_mobile/pages/terminal_page.dart';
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

Agent _agentWithSsh() => Agent.fromJson({
      'id': 'ag-1',
      'hostname': 'web-1',
      'ip': '10.0.0.1',
      'status': 'online',
      'capabilities': [
        {
          'type': 'remote-services',
          'metadata': {
            'ssh': {'host': '10.0.0.1', 'port': 22, 'running': true},
          },
        },
      ],
    });

/// adapter that blocks until the gate opens, then returns the ticket response.
class _GatedAdapter implements HttpClientAdapter {
  _GatedAdapter(this.gate);

  final Completer<void> gate;

  @override
  Future<ResponseBody> fetch(RequestOptions options,
      Stream<Uint8List>? requestStream, Future<void>? cancelFuture) async {
    await gate.future;
    return ResponseBody.fromString(
        jsonEncode(
            {'ticket': 'tk-9', 'expires_at': '2030-01-01T00:00:00Z'}),
        200,
        headers: {
          Headers.contentTypeHeader: [Headers.jsonContentType],
        });
  }

  @override
  void close({bool force = false}) {}
}

/// ticket adapter for the same-frame double-tap race (W8 residual) case: the first call blocks on the gate,
/// returns 500 after the gate opens (old generation fails); the second call immediately returns 200 (new generation succeeds).
class _RaceAdapter implements HttpClientAdapter {
  _RaceAdapter(this.gate);

  final Completer<void> gate;
  int calls = 0;

  ResponseBody _body(int status, Object? body) => ResponseBody.fromString(
        jsonEncode(body),
        status,
        headers: {
          Headers.contentTypeHeader: [Headers.jsonContentType],
        },
      );

  @override
  Future<ResponseBody> fetch(RequestOptions options,
      Stream<Uint8List>? requestStream, Future<void>? cancelFuture) async {
    calls++;
    if (calls == 1) {
      await gate.future;
      return _body(500, {'error': 'stale generation ticket'});
    }
    return _body(200,
        {'ticket': 'tk-race', 'expires_at': '2030-01-01T00:00:00Z'});
  }

  @override
  void close({bool force = false}) {}
}

class _UrlSettings extends SettingsNotifier {
  _UrlSettings(this.url, {this.selfSigned = false});

  final String url;
  final bool selfSigned;

  @override
  SettingsState build() =>
      SettingsState(serverUrl: url, allowSelfSigned: selfSigned, loaded: true);
}

void main() {
  test('sshService：running 的 ssh 上报解析出 host:port', () {
    final ssh = _agentWithSsh().sshService;
    expect(ssh, isNotNull);
    expect(ssh!.host, '10.0.0.1');
    expect(ssh.port, 22);
  });

  test('sshService：未上报或未运行时为 null', () {
    final noCap = Agent.fromJson({
      'id': 'a',
      'hostname': 'h',
      'ip': '1.1.1.1',
      'status': 'online',
      'capabilities': <Map<String, dynamic>>[
        {
          'type': 'remote-services',
          'metadata': {
            'ssh': {'port': 22, 'running': false},
          },
        },
      ],
    });
    expect(noCap.sshService, isNull);
    final noMeta = Agent.fromJson({
      'id': 'a',
      'hostname': 'h',
      'ip': '1.1.1.1',
      'status': 'online',
      'capabilities': <Map<String, dynamic>>[
        {'type': 'cron'},
      ],
    });
    expect(noMeta.sshService, isNull);
  });

  testWidgets('终端页：ticket 失败显示错误横幅（不连 WS）', (tester) async {
    final adapter = MockAdapter(); // no /tickets route registered -> 404
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(() => _UrlSettings('http://test')),
        apiProvider.overrideWith((ref) async =>
            CockpitApi(ApiClient.forTest(dio))),
      ],
      child: MaterialApp(
        home: TerminalPage(
          agent: _agentWithSsh(),
          ssh: SshService(host: '10.0.0.1', port: 22),
        ),
      ),
    ));
    // connecting shows an infinite progress animation; pumpAndSettle only stops once the error state is removed
    await tester.pump();
    await tester.pump();
    await tester.pumpAndSettle();

    // 404 -> DioException text goes into the error banner; retry button is tappable
    expect(find.byIcon(Icons.error_outline), findsOneWidget);
    expect(find.byIcon(Icons.refresh), findsOneWidget);
  });

  testWidgets('终端页：本地 WS 全链路——连通、下行消息、重连、关闭',
      (tester) async {
    // real WebSocket server: bind/listen must run in the real async zone (they block in the fake zone),
    // flutter_test's HttpOverrides must also be restored first, otherwise the real handshake is hijacked.
    final sessions = <WebSocket>[];
    final inputs = <String>[];
    final upgrades = <String?>[];
    final server = (await tester.runAsync(() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final s = await HttpServer.bind('127.0.0.1', 0);
        s.listen((req) async {
          final ws = await WebSocketTransformer.upgrade(req,
              protocolSelector: (protocols) => protocols.first);
          upgrades.add(ws.protocol);
          sessions.add(ws);
          ws.add(jsonEncode({'type': 'data', 'data': 'welcome\r\n'}));
          ws.add(jsonEncode({'type': 'error', 'message': 'boom'}));
          ws.add('not-json');
          ws.add(jsonEncode(<Object?>[])); // JSON but not a Map
          ws.listen((msg) => inputs.add(msg as String));
        });
        return s;
      } finally {
        HttpOverrides.global = saved;
      }
    }))!;

    final adapter = MockAdapter()
      ..on('POST', '/api/remote/tickets', 200,
          {'ticket': 'tk-1', 'expires_at': '2030-01-01T00:00:00Z'})
      ..on('POST', '/api/remote/tickets', 200,
          {'ticket': 'tk-2', 'expires_at': '2030-01-01T00:00:00Z'});
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(
            () => _UrlSettings('http://127.0.0.1:${server.port}')),
        apiProvider.overrideWith(
            (ref) async => CockpitApi(ApiClient.forTest(dio))),
      ],
      child: MaterialApp(
        home: TerminalPage(
          agent: _agentWithSsh(),
          ssh: SshService(host: '10.0.0.1', port: 22),
        ),
      ),
    ));
    // first connect: tickets finish via the mock, IOWebSocketChannel handshake is lazy,
    // page enters connected (refresh visible); the real handshake only happens in the real async zone --
    // tapping retry inside runAsync triggers the second round, so the full path lands in the real zone.
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    expect(find.byType(LinearProgressIndicator), findsNothing);

    await tester.runAsync(() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final btn = tester.widget<IconButton>(find.ancestor(
            of: find.byIcon(Icons.refresh),
            matching: find.byType(IconButton)));
        btn.onPressed!();
        for (var i = 0; i < 50 && upgrades.isEmpty; i++) {
          await Future<void>.delayed(const Duration(milliseconds: 100));
        }
      } finally {
        HttpOverrides.global = saved;
      }
    });
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));

    // first round consumes tk-1 (fake zone never finishes the handshake); retry uses tk-2 to complete the real upgrade,
    // the ticket is carried as the WS subprotocol
    expect(upgrades, isNotEmpty);
    expect(upgrades.last, 'tk-2');
    expect(find.byIcon(Icons.error_outline), findsNothing);

    // keyboard output callback -> input message sent to the server (onOutput forwarding chain)
    await tester.runAsync(() async {
      final tv = tester.widget<TerminalView>(find.byType(TerminalView));
      tv.terminal.onOutput!('ls\r\n');
      await Future<void>.delayed(const Duration(milliseconds: 200));
    });
    expect(
        inputs.any((m) => m.contains('"type":"input"') && m.contains('ls')),
        isTrue);

    // server sends a close frame -> error banner (real-zone message dispatch needs a few extra pumps).
    // first-round fake-zone handshake is deferred to the real zone: tk-2 is accepted first, the active connection is
    // sessions.first (sessions.last is the tk-1 connection already closed during refresh).
    await tester.runAsync(() async {
      sessions.first.add(jsonEncode({'type': 'close'}));
      await Future<void>.delayed(const Duration(milliseconds: 800));
    });
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    await tester.pump(const Duration(milliseconds: 200));
    // _fail on a normal server close in connected state only sets the error state, does not overwrite the text (empty banner)
    expect(find.byIcon(Icons.error_outline), findsOneWidget);

    // actively unmount the widget -> dispose triggers sink.close(), which arms a 5s close-timeout Timer;
    // advance fake time to settle it, otherwise _verifyInvariants reports timersPending.
    await tester.pumpWidget(const SizedBox());
    await tester.pump(const Duration(seconds: 5));
    await tester.runAsync(() => server.close());
  });

  testWidgets('终端页：重连后旧连接 close 不触发错误横幅（W8 回归）',
      (tester) async {
    // two refreshes each build a real WS session in the real zone: the first refresh creates
    // session[0] (generation 1), the second refresh creates session[1] (generation 2) and closes
    // session[0]. asserts closing the old connection does not trigger _fail, and the new connection keeps no error banner.
    final sessions = <WebSocket>[];
    final upgrades = <String?>[];
    final server = (await tester.runAsync(() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final s = await HttpServer.bind('127.0.0.1', 0);
        s.listen((req) async {
          final ws = await WebSocketTransformer.upgrade(req,
              protocolSelector: (protocols) => protocols.first);
          upgrades.add(ws.protocol);
          sessions.add(ws);
          ws.listen((_) {});
        });
        return s;
      } finally {
        HttpOverrides.global = saved;
      }
    }))!;

    final adapter = MockAdapter()
      ..on('POST', '/api/remote/tickets', 200,
          {'ticket': 'tk-1', 'expires_at': '2030-01-01T00:00:00Z'})
      ..on('POST', '/api/remote/tickets', 200,
          {'ticket': 'tk-2', 'expires_at': '2030-01-01T00:00:00Z'})
      ..on('POST', '/api/remote/tickets', 200,
          {'ticket': 'tk-3', 'expires_at': '2030-01-01T00:00:00Z'});
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(
            () => _UrlSettings('http://127.0.0.1:${server.port}')),
        apiProvider.overrideWith(
            (ref) async => CockpitApi(ApiClient.forTest(dio))),
      ],
      child: MaterialApp(
        home: TerminalPage(
          agent: _agentWithSsh(),
          ssh: SshService(host: '10.0.0.1', port: 22),
        ),
      ),
    ));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    expect(find.byType(LinearProgressIndicator), findsNothing);

    Future<void> refreshOnce() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final btn = tester.widget<IconButton>(find.ancestor(
            of: find.byIcon(Icons.refresh),
            matching: find.byType(IconButton)));
        btn.onPressed!();
        for (var i = 0; i < 50 && sessions.length < 2; i++) {
          await Future<void>.delayed(const Duration(milliseconds: 100));
        }
        // let the new channel handshake and old channel close settle
        await Future<void>.delayed(const Duration(milliseconds: 500));
      } finally {
        HttpOverrides.global = saved;
      }
    }

    await tester.runAsync(refreshOnce);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    expect(sessions.length, greaterThanOrEqualTo(1));
    expect(find.byIcon(Icons.error_outline), findsNothing,
        reason: 'first refresh 后不应有错误横幅');

    await tester.runAsync(refreshOnce);
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    expect(sessions.length, greaterThanOrEqualTo(2));
    expect(upgrades.length, greaterThanOrEqualTo(2));
    expect(find.byIcon(Icons.error_outline), findsNothing,
        reason: 'second refresh 后不应有错误横幅');

    // old connection (sessions.first) closes: generation guard blocks the old subscription callback, new connection has no banner.
    await tester.runAsync(() async {
      sessions[0].close();
      await Future<void>.delayed(const Duration(milliseconds: 800));
    });
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    await tester.pump(const Duration(milliseconds: 200));
    expect(find.byIcon(Icons.error_outline), findsNothing);

    await tester.pumpWidget(const SizedBox());
    await tester.pump(const Duration(seconds: 5));
    await tester.runAsync(() => server.close());
  });

  testWidgets('终端页：重连失败 → 旧连接被关闭且终端输出断开（W8 回归）',
      (tester) async {
    // first build a real WS connection (old connection), then make the next refresh's ticket request
    // return 500 -- assert the catch branch closes the old channel (server observes the disconnect) and the error banner appears.
    final sessions = <WebSocket>[];
    final currentClosed = Completer<void>();
    WebSocket? currentSession;
    final server = (await tester.runAsync(() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final s = await HttpServer.bind('127.0.0.1', 0);
        s.listen((req) async {
          final ws = await WebSocketTransformer.upgrade(req,
              protocolSelector: (protocols) => protocols.first);
          sessions.add(ws);
          currentSession = ws;
          ws.listen((_) {}, onDone: () {
            if (!currentClosed.isCompleted) currentClosed.complete();
          });
        });
        return s;
      } finally {
        HttpOverrides.global = saved;
      }
    }))!;

    final adapter = MockAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(
            () => _UrlSettings('http://127.0.0.1:${server.port}')),
        apiProvider.overrideWith(
            (ref) async => CockpitApi(ApiClient.forTest(dio))),
      ],
      child: MaterialApp(
        home: TerminalPage(
          agent: _agentWithSsh(),
          ssh: SshService(host: '10.0.0.1', port: 22),
        ),
      ),
    ));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    expect(find.byIcon(Icons.refresh), findsOneWidget);

    // first refresh: register ticket and build a real WS session in the real zone
    adapter.on('POST', '/api/remote/tickets', 200,
        {'ticket': 'tk-1', 'expires_at': '2030-01-01T00:00:00Z'});
    await tester.runAsync(() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final btn = tester.widget<IconButton>(find.ancestor(
            of: find.byIcon(Icons.refresh),
            matching: find.byType(IconButton)));
        btn.onPressed!();
        for (var i = 0; i < 50 && sessions.isEmpty; i++) {
          await Future<void>.delayed(const Duration(milliseconds: 100));
        }
        await Future<void>.delayed(const Duration(milliseconds: 300));
      } finally {
        HttpOverrides.global = saved;
      }
    });
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    expect(sessions, isNotEmpty,
        reason: '旧连接应已在服务端建立');
    expect(currentSession, isNotNull);

    // next refresh returns ticket 500 -> catch branch goes through _fail and closes the old channel
    adapter.on('POST', '/api/remote/tickets', 500, {'error': 'server error'});
    await tester.runAsync(() async {
      final btn = tester.widget<IconButton>(find.ancestor(
          of: find.byIcon(Icons.refresh),
          matching: find.byType(IconButton)));
      btn.onPressed!();
      for (var i = 0; i < 50 && !currentClosed.isCompleted; i++) {
        await Future<void>.delayed(const Duration(milliseconds: 100));
      }
      await Future<void>.delayed(const Duration(milliseconds: 800));
    });
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));

    // server has observed the old WS disconnect -> catch closing the old channel took effect
    expect(currentClosed.isCompleted, isTrue,
        reason: '重连失败后旧 WS socket 应被关闭');
    // error banner appears
    expect(find.byIcon(Icons.error_outline), findsOneWidget);

    await tester.pumpWidget(const SizedBox());
    await tester.pump(const Duration(seconds: 5));
    await tester.runAsync(() => server.close());
  });

  testWidgets('终端页：重连同帧双击 → 旧代失败不误关新连接（W8 残余回归）',
      (tester) async {
    // old generation (gen2) ticket blocks; new generation (gen3) ticket succeeds immediately and builds a real WS.
    // after the old generation is released and returns 500, the catch branch must not wrongly close the new connection's channel due to a stale generation,
    // nor put the new connection into the error state (before the fix it wrongly closed sessions.last).
    final sessions = <WebSocket>[];
    final closed = <bool>[];
    final server = (await tester.runAsync(() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final s = await HttpServer.bind('127.0.0.1', 0);
        s.listen((req) async {
          final ws = await WebSocketTransformer.upgrade(req,
              protocolSelector: (protocols) => protocols.first);
          sessions.add(ws);
          closed.add(false);
          ws.listen((_) {},
              onDone: () => closed[closed.length - 1] = true);
        });
        return s;
      } finally {
        HttpOverrides.global = saved;
      }
    }))!;

    // do not mock ticket on the first round: 404 fails fast (fake-async safe) -> error state shows the retry button
    final adapter = MockAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(
            () => _UrlSettings('http://127.0.0.1:${server.port}')),
        apiProvider.overrideWith(
            (ref) async => CockpitApi(ApiClient.forTest(dio))),
      ],
      child: MaterialApp(
        home: TerminalPage(
          agent: _agentWithSsh(),
          ssh: SshService(host: '10.0.0.1', port: 22),
        ),
      ),
    ));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    expect(find.byIcon(Icons.refresh), findsOneWidget);

    // same-frame double tap: both onPressed fire synchronously (the button only rebuilds away next frame)
    final gate = Completer<void>();
    dio.httpClientAdapter = _RaceAdapter(gate);
    await tester.runAsync(() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final btn = tester.widget<IconButton>(find.ancestor(
            of: find.byIcon(Icons.refresh),
            matching: find.byType(IconButton)));
        btn.onPressed!();
        btn.onPressed!();
        // wait for the new generation (gen3) real WS connection
        for (var i = 0; i < 50 && sessions.isEmpty; i++) {
          await Future<void>.delayed(const Duration(milliseconds: 100));
        }
        await Future<void>.delayed(const Duration(milliseconds: 300));
      } finally {
        HttpOverrides.global = saved;
      }
    });
    expect(sessions, isNotEmpty, reason: '新代连接应已建立');

    // release old-generation ticket -> 500 -> catch; the old generation is stale, must not wrongly close the new connection
    await tester.runAsync(() async {
      gate.complete();
      await Future<void>.delayed(const Duration(milliseconds: 600));
    });
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));

    expect(find.byIcon(Icons.error_outline), findsNothing,
        reason: '旧代失败不得把新连接置为错误态');
    expect(closed.last, isFalse,
        reason: '旧代 catch 不得误关新代已建立的 WS 连接');
    expect(find.byIcon(Icons.refresh), findsOneWidget,
        reason: '新连接仍处于 connected（重连按钮可见）');

    await tester.pumpWidget(const SizedBox());
    await tester.pump(const Duration(seconds: 5));
    await tester.runAsync(() => server.close());
  });

  testWidgets('终端页：ticket 返回前页面已退出 → 放弃连接并关闭 channel',
      (tester) async {
    // gated adapter: the tickets request hangs, released after the page unmounts -> !mounted branch
    final gate = Completer<void>();
    final adapter = _GatedAdapter(gate);
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(() => _UrlSettings('http://127.0.0.1:9')),
        apiProvider.overrideWith(
            (ref) async => CockpitApi(ApiClient.forTest(dio))),
      ],
      child: MaterialApp(
        home: TerminalPage(
          agent: _agentWithSsh(),
          ssh: SshService(host: '10.0.0.1', port: 22),
        ),
      ),
    ));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 100));

    // leave the page while authenticating; after the ticket is released _connect resumes -> mounted=false ->
    // close the channel just opened, no setState
    await tester.pumpWidget(const SizedBox());
    gate.complete();
    // the sink.close timeout Timer needs fake time advanced to be cleared
    await tester.pump(const Duration(seconds: 6));
    await tester.pump(const Duration(milliseconds: 200));
  });

  testWidgets('终端页：https 自签 → wss 分支连通', (tester) async {
    final ctx = SecurityContext()
      ..useCertificateChain(
          '${Directory.current.path}/test/fixtures/localhost-cert.pem')
      ..usePrivateKey(
          '${Directory.current.path}/test/fixtures/localhost-key.pem');
    final upgrades2 = <String?>[];
    final server = (await tester.runAsync(() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final s = await HttpServer.bindSecure('127.0.0.1', 0, ctx);
        s.listen((req) async {
          final ws = await WebSocketTransformer.upgrade(req,
              protocolSelector: (protocols) => protocols.first);
          upgrades2.add(ws.protocol);
          ws.listen((_) {});
        });
        return s;
      } finally {
        HttpOverrides.global = saved;
      }
    }))!;

    // no tickets route registered on the first round (404) -> page stays in error state with no channel created,
    // avoiding a mock handshake in the fake zone leaving an unhandled WS error behind
    final adapter = MockAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(() =>
            _UrlSettings('https://127.0.0.1:${server.port}',
                selfSigned: true)),
        apiProvider.overrideWith(
            (ref) async => CockpitApi(ApiClient.forTest(dio))),
      ],
      child: MaterialApp(
        home: TerminalPage(
          agent: _agentWithSsh(),
          ssh: SshService(host: '10.0.0.1', port: 22),
        ),
      ),
    ));
    // first-round ticket 404 settles (fake-zone microtasks are enough)
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));

    // inject the ticket response for refresh (the first-round 404 was already consumed into the error state)
    adapter.on('POST', '/api/remote/tickets', 200,
        {'ticket': 'tk-wss', 'expires_at': '2030-01-01T00:00:00Z'});

    // retry triggers the real wss handshake (allowSelfSigned -> badCertificateCallback accepts;
    // customClient bypasses flutter_test's HttpOverrides, must stay in the real zone)
    await tester.runAsync(() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final btn = tester.widget<IconButton>(find.ancestor(
            of: find.byIcon(Icons.refresh),
            matching: find.byType(IconButton)));
        btn.onPressed!();
        for (var i = 0; i < 50 && upgrades2.isEmpty; i++) {
          await Future<void>.delayed(const Duration(milliseconds: 100));
        }
      } finally {
        HttpOverrides.global = saved;
      }
    });
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));

    expect(upgrades2, isNotEmpty);
    expect(upgrades2.last, 'tk-wss');

    await tester.runAsync(() => server.close());
  });

  testWidgets('终端页：WS 握手被拒 → stream onError 显示连接错误文案',
      (tester) async {
    // server replies 400 (not 101) after finishing the TCP + HTTP request read:
    // dart:io WebSocket.connect rejects with WebSocketException (not upgraded)
    // -> the web_socket_channel adapter wraps connection-phase exceptions into
    // a WebSocketChannelException and delivers it via channel.stream addError
    // (adapter_web_socket_channel.dart onError branch: addError+close),
    // which really triggers the page's onError branch (previously registered KNOWN_UNCOVERABLE),
    // and the banner shows "连接错误：<异常>".
    //
    // note: SDK-related constraint (measured on Dart 3.13 / Flutter 3.47) -- illegal post-upgrade protocol
    // frames take the stream onDone silent-close path (websocket_impl.dart only _controller.close() for protocol
    // errors, no addError), so the onError branch cannot be triggered that way;
    // a connection-phase rejection is the reliable injection point for stream onError.
    //
    // another constraint: dart:io connect's internal scheduling does not advance under FakeAsync, so the
    // first-round connection triggered by initState can never reach the network (IOWebSocketChannel's wrapped-Future
    // lazy handshake still lets the page enter connected state) -- same fix as the local WS full-path case:
    // first do not mock the ticket so 404 fails fast (fake-async safe), then restore HttpOverrides inside
    // runAsync's real zone and start the real connection by pressing retry.
    final rejected = Completer<void>();
    final server = (await tester.runAsync(() async {
      final s = await ServerSocket.bind('127.0.0.1', 0);
      s.listen((sock) async {
        try {
          final it = StreamIterator(sock);
          final buf = <int>[];
          // read the complete HTTP request headers before replying, avoiding a mid-flight disconnect causing ambiguous client retries
          while (!utf8.decode(buf, allowMalformed: true).contains('\r\n\r\n')) {
            if (!await it.moveNext()) return;
            buf.addAll(it.current as List<int>);
          }
          sock.add(utf8.encode(
              'HTTP/1.1 400 Bad Request\r\nContent-Length: 0\r\n\r\n'));
          await sock.flush();
          rejected.complete();
          await sock.close();
        } catch (_) {
          sock.destroy();
        }
      });
      return s;
    }))!;

    // do not mock ticket on the first round: 404 fails fast (fake-async safe) -> error state shows the retry button
    final adapter = MockAdapter();
    final dio = Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter;
    await tester.pumpWidget(ProviderScope(
      overrides: [
        settingsProvider.overrideWith(
            () => _UrlSettings('http://127.0.0.1:${server.port}')),
        apiProvider.overrideWith(
            (ref) async => CockpitApi(ApiClient.forTest(dio))),
      ],
      child: MaterialApp(
        home: TerminalPage(
          agent: _agentWithSsh(),
          ssh: SshService(host: '10.0.0.1', port: 22),
        ),
      ),
    ));
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    expect(find.byIcon(Icons.refresh), findsOneWidget);

    // start the real connection in the real async zone: restore HttpOverrides (otherwise the handshake is hijacked),
    // press the retry button -> wait for the 400 reply to settle + the client connect future rejection to be delivered
    adapter.on('POST', '/api/remote/tickets', 200,
        {'ticket': 'tk-err', 'expires_at': '2030-01-01T00:00:00Z'});
    await tester.runAsync(() async {
      final saved = HttpOverrides.current;
      HttpOverrides.global = null;
      try {
        final btn = tester.widget<IconButton>(find.ancestor(
            of: find.byIcon(Icons.refresh),
            matching: find.byType(IconButton)));
        btn.onPressed!();
        for (var i = 0; i < 50 && !rejected.isCompleted; i++) {
          await Future<void>.delayed(const Duration(milliseconds: 100));
        }
        await Future<void>.delayed(const Duration(milliseconds: 800));
      } finally {
        HttpOverrides.global = saved;
      }
    });
    await tester.pump();
    await tester.pump(const Duration(milliseconds: 200));
    await tester.pump(const Duration(milliseconds: 200));
    expect(rejected.isCompleted, isTrue);
    // onError: banner writes "连接错误：<异常>" and sets the error state
    // (onDone's "连接已关闭" does not overwrite the already-written onError text)
    expect(find.byIcon(Icons.error_outline), findsOneWidget);
    final errText = tester.widget<Text>(find.descendant(
        of: find.byType(Expanded), matching: find.byType(Text)));
    expect(errText.data, startsWith('连接错误：'));

    // unmount -> dispose -> sink.close() arms a 5s close-timeout Timer, advance fake time
    await tester.pumpWidget(const SizedBox());
    await tester.pump(const Duration(seconds: 5));
    await tester.runAsync(() => server.close());
  });

}
