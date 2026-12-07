import 'dart:async';
import 'dart:convert';
import 'dart:io';
import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:cockpit_mobile/api/client.dart';

/// programmable mock adapter: registers responses by (method, path), records the Authorization header of each request.
class MockAdapter implements HttpClientAdapter {
  /// responses for the same (method, path) pop in registration order, supports the 401->200 sequence.
  final responses = <String, List<ResponseBody>>{};
  final authHeaders = <String?>[];

  void on(String method, String path, int status, Object? body) {
    responses.putIfAbsent('$method $path', () => []).add(
          ResponseBody.fromString(
            jsonEncode(body),
            status,
            headers: {
              Headers.contentTypeHeader: [Headers.jsonContentType],
            },
          ),
        );
  }

  @override
  Future<ResponseBody> fetch(
      RequestOptions options,
      Stream<Uint8List>? requestStream,
      Future<void>? cancelFuture) async {
    final key = '${options.method} ${options.path}';
    authHeaders.add(options.headers['Authorization'] as String?);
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

void main() {
  group('ApiClient', () {
    test('baseUrl 规范化去尾斜杠', () async {
      final c = await ApiClient.create(
          baseUrl: 'https://cockpit.example.com/',
          allowSelfSigned: false);
      expect(c.dio.options.baseUrl, 'https://cockpit.example.com');
    });

    test('请求自动附带 Authorization 头', () async {
      final adapter = MockAdapter()
        ..on('GET', '/api/agents', 200, <Object?>[]);
      final dio = Dio(BaseOptions(baseUrl: 'http://x'))
        ..httpClientAdapter = adapter;
      final client = ApiClient.forTest(dio)..updateToken('jwt-1');
      final r = await client.dio.get<List<dynamic>>('/api/agents');
      expect(r.statusCode, 200);
      expect(adapter.authHeaders.single, 'Bearer jwt-1');
    });

    test('401 → 刷新 → 原请求以新 token 重放一次', () async {
      final adapter = MockAdapter()
        ..on('GET', '/api/agents', 401, {'error': 'expired'})
        ..on('POST', '/api/auth/refresh', 200, {'token': 'jwt-2'})
        ..on('GET', '/api/agents', 200, [
          {'id': 'ag-1'}
        ]);
      final dio = Dio(BaseOptions(baseUrl: 'http://x'))
        ..httpClientAdapter = adapter;
      String? refreshed;
      final client = ApiClient.createWith(
          dio: dio,
          initialToken: 'jwt-1',
          onTokenRefreshed: (t) => refreshed = t);
      final r = await client.dio.get<List<dynamic>>('/api/agents');
      expect(r.statusCode, 200);
      expect(refreshed, 'jwt-2');
      // request sequence: initial 401 (old header) -> refresh (carries old header, backend identifies session by it) -> replay (new header)
      expect(
          adapter.authHeaders.where((h) => h == 'Bearer jwt-1').length, 2);
      expect(
          adapter.authHeaders.where((h) => h == 'Bearer jwt-2').length, 1);
    });

    test('刷新失败 → 回调 onUnauthorized（登出）且异常上抛', () async {
      final adapter = MockAdapter()
        ..on('GET', '/api/agents', 401, {'error': 'expired'})
        ..on('POST', '/api/auth/refresh', 401, {'error': 'expired too'});
      final dio = Dio(BaseOptions(baseUrl: 'http://x'))
        ..httpClientAdapter = adapter;
      var unauthorized = false;
      final client = ApiClient.createWith(
          dio: dio,
          initialToken: 'jwt-1',
          onUnauthorized: () async => unauthorized = true);
      await expectLater(
          client.dio.get('/api/agents'), throwsA(isA<DioException>()));
      expect(unauthorized, isTrue);
    });

    test('刷新 200 但无 token → 视为刷新失败走登出', () async {
      final adapter = MockAdapter()
        ..on('GET', '/api/agents', 401, {'error': 'expired'})
        ..on('POST', '/api/auth/refresh', 200, {'token': null});
      final dio = Dio(BaseOptions(baseUrl: 'http://x'))
        ..httpClientAdapter = adapter;
      var unauthorized = false;
      final client = ApiClient.createWith(
          dio: dio,
          initialToken: 'jwt-1',
          onUnauthorized: () async => unauthorized = true);
      await expectLater(
          client.dio.get('/api/agents'), throwsA(isA<DioException>()));
      expect(unauthorized, isTrue);
    });

    test('刷新响应非对象（解析异常）→ 通用 catch 走登出', () async {
      final adapter = MockAdapter()
        ..on('GET', '/api/agents', 401, {'error': 'expired'})
        // intentionally return a JSON string: resp.data['token'] throws TypeError instead of DioException
        ..on('POST', '/api/auth/refresh', 200, 'plain');
      final dio = Dio(BaseOptions(baseUrl: 'http://x'))
        ..httpClientAdapter = adapter;
      var unauthorized = false;
      final client = ApiClient.createWith(
          dio: dio,
          initialToken: 'jwt-1',
          onUnauthorized: () async => unauthorized = true);
      await expectLater(
          client.dio.get('/api/agents'), throwsA(isA<DioException>()));
      expect(unauthorized, isTrue);
    });

    test('health()：create 真实链路（本地 server，自签开关两分支）', () async {
      final server = await HttpServer.bind('127.0.0.1', 0);
      server.listen((req) async {
        req.response.statusCode = 200;
        await req.response.close();
      });
      try {
        final base = 'http://127.0.0.1:${server.port}';
        final strict = await ApiClient.create(
            baseUrl: '$base/', allowSelfSigned: false);
        await strict.health();
        expect(strict.dio.options.baseUrl, base);

        final lax = await ApiClient.create(
            baseUrl: base, allowSelfSigned: true, initialToken: 'jwt-1');
        await lax.health();
        expect(lax.dio.options.baseUrl, base);
      } finally {
        await server.close();
      }
    });
  });
}
