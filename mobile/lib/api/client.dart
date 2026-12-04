import 'dart:io';

import 'package:dio/dio.dart';
import 'package:dio/io.dart';
import 'package:meta/meta.dart';

/// server API client: switchable base URL, automatic JWT attachment, a single
/// 401 refresh-and-replay, plus an explicit self-signed cert switch (strict by default; see mobile-design D4/D5).
class ApiClient {
  ApiClient._(this.dio);

  /// Testing only: inject a preconfigured Dio (mock adapter).
  @visibleForTesting
  ApiClient.forTest(this.dio) {
    _installInterceptors();
  }

  /// Testing only: inject a Dio together with the full callbacks (401 refresh chain verification).
  @visibleForTesting
  ApiClient.createWith({
    required this.dio,
    String? initialToken,
    void Function(String token)? onTokenRefreshed,
    Future<void> Function()? onUnauthorized,
  }) {
    _token = initialToken;
    _onTokenRefreshed = onTokenRefreshed;
    _onUnauthorized = onUnauthorized;
    _installInterceptors();
  }

  final Dio dio;
  String? _token;
  void Function(String token)? _onTokenRefreshed;
  Future<void> Function()? _onUnauthorized;

  static Future<ApiClient> create({
    required String baseUrl,
    required bool allowSelfSigned,
    String? initialToken,
    void Function(String token)? onTokenRefreshed,
    Future<void> Function()? onUnauthorized,
  }) async {
    final dio = Dio(BaseOptions(
      baseUrl: _normalize(baseUrl),
      connectTimeout: const Duration(seconds: 8),
      receiveTimeout: const Duration(seconds: 20),
    ));
    final client = ApiClient._(dio)
      .._token = initialToken
      .._onTokenRefreshed = onTokenRefreshed
      .._onUnauthorized = onUnauthorized;
    await client._configureAdapter(allowSelfSigned);
    client._installInterceptors();
    return client;
  }

  static String _normalize(String url) =>
      url.endsWith('/') ? url.substring(0, url.length - 1) : url;

  Future<void> _configureAdapter(bool allowSelfSigned) async {
    final adapter = dio.httpClientAdapter as IOHttpClientAdapter;
    adapter.createHttpClient = () {
      final http = HttpClient();
      if (allowSelfSigned) {
        http.badCertificateCallback = (_, _, _) => true;
      }
      return http;
    };
  }

  void _installInterceptors() {
    dio.interceptors.add(InterceptorsWrapper(
      onRequest: (options, handler) {
        final t = _token;
        if (t != null && t.isNotEmpty) {
          options.headers['Authorization'] = 'Bearer $t';
        }
        handler.next(options);
      },
      onError: (e, handler) async {
        if (e.response?.statusCode != 401) return handler.next(e);
        // A 401 raised by the refresh request itself no longer triggers a refresh (otherwise infinite recursion); hand it straight to onUnauthorized.
        if (e.requestOptions.extra['skipRefresh'] == true) {
          await _onUnauthorized?.call();
          return handler.next(e);
        }
        // 401 -> attempt a single refresh and replay the request; a failed refresh counts as logout.
        try {
          final resp = await dio.post('/api/auth/refresh',
              options: Options(extra: {'skipAuth': true, 'skipRefresh': true}));
          final newToken = resp.data['token'] as String?;
          if (newToken == null || newToken.isEmpty) {
            throw DioException(requestOptions: e.requestOptions);
          }
          _token = newToken;
          _onTokenRefreshed?.call(newToken);
          final opts = Options(
            method: e.requestOptions.method,
            headers: <String, dynamic>{}
              ..addAll(e.requestOptions.headers)
              ..['Authorization'] = 'Bearer $newToken',
          );
          final replay = await dio.request<void>(e.requestOptions.path,
              data: e.requestOptions.data,
              queryParameters: e.requestOptions.queryParameters,
              options: opts);
          return handler.resolve(replay);
        } on DioException catch (_) {
          await _onUnauthorized?.call();
          return handler.next(e);
        } catch (_) {
          await _onUnauthorized?.call();
          return handler.next(e);
        }
      },
    ));
  }

  void updateToken(String? token) => _token = token;

  /// GET /health (setup page connection test, no authentication required).
  Future<void> health() async {
    await dio.get<String>('/health',
        options: Options(extra: {'skipAuth': true}));
  }
}
