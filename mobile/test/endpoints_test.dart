import 'dart:convert';
import 'dart:typed_data';

import 'package:dio/dio.dart';
import 'package:flutter_test/flutter_test.dart';

import 'package:cockpit_mobile/api/client.dart';
import 'package:cockpit_mobile/api/endpoints.dart';

class MockAdapter implements HttpClientAdapter {
  final responses = <String, List<ResponseBody>>{};
  final requests = <String, Object?>{};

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
    requests[key] = {
      'query': options.queryParameters,
      'data': options.data,
    };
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

CockpitApi _api(MockAdapter adapter) =>
    CockpitApi(ApiClient.forTest(Dio(BaseOptions(baseUrl: 'http://test'))
      ..httpClientAdapter = adapter));

void main() {
  test('login：POST body 与解析', () async {
    final a = MockAdapter()
      ..on('POST', '/api/auth/login', 200, {
        'token': 'jwt-1',
        'user_id': '1',
        'username': 'alice',
        'role': 'admin',
      });
    final api = _api(a);
    final r = await api.login('alice', 'pw');
    expect(r.token, 'jwt-1');
    expect(r.username, 'alice');
    expect(r.requiresTotp, isFalse);
    expect(
        (a.requests['POST /api/auth/login'] as Map)['data'],
        {'username': 'alice', 'password': 'pw'});
  });

  test('verifyTotp：POST tmp_token 与解析', () async {
    final a = MockAdapter()
      ..on('POST', '/api/auth/totp/verify', 200,
          {'token': 'jwt-2', 'username': 'bob', 'role': 'viewer'});
    final r = await _api(a).verifyTotp('123456', 'tmp-1');
    expect(r.token, 'jwt-2');
    expect((a.requests['POST /api/auth/totp/verify'] as Map)['data'],
        {'code': '123456', 'tmp_token': 'tmp-1'});
  });

  test('agents/alerts/readAll/containers：方法路径与形状', () async {
    final a = MockAdapter()
      ..on('GET', '/api/agents', 200, [
        {
          'id': 'ag-1',
          'hostname': 'h1',
          'ip': '1.1.1.1',
          'status': 'online',
          'capabilities': [
            {'type': 'docker-api'}
          ],
        }
      ])
      ..on('GET', '/api/alerts', 200, {
        'data': [
          {'id': 'al-1', 'type': 'error', 'title': 't', 'message': 'm'}
        ]
      })
      ..on('PUT', '/api/alerts/read-all', 200, {})
      ..on('GET', '/api/docker/agents/ag-1/containers', 200, [
        {'ID': 'c1', 'Name': '/web', 'Image': 'nginx', 'State': 'running',
         'Status': 'Up', 'Created': 1758500000}
      ]);
    final api = _api(a);

    final agents = await api.agents();
    expect(agents, hasLength(1));
    expect(agents.first.hasDocker, isTrue);

    final alerts = await api.alerts();
    expect(alerts.first.type, 'error');
    expect(alerts.first.read, isFalse);

    await api.readAllAlerts();
    expect(a.requests.containsKey('PUT /api/alerts/read-all'), isTrue);

    final cs = await api.containers('ag-1');
    expect(cs.first.name, '/web'); // raw Docker Name keeps the leading slash
    expect((a.requests['GET /api/docker/agents/ag-1/containers'] as Map)['query'],
        {'all': true});
  });

  test('containerAction：白名单外抛 ArgumentError', () async {
    final a = MockAdapter();
    expect(() => _api(a).containerAction('ag', 'c1', 'rm'),
        throwsArgumentError);
    expect(a.requests, isEmpty);
  });

  test('containerAction：白名单内放行', () async {
    final a = MockAdapter()
      ..on('POST', '/api/docker/agents/ag-1/containers/c1/restart', 200, {});
    await _api(a).containerAction('ag-1', 'c1', 'restart');
    expect(a.requests.containsKey('POST /api/docker/agents/ag-1/containers/c1/restart'),
        isTrue);
  });

  test('status：GET /api/status 聚合解析', () async {
    final a = MockAdapter()
      ..on('GET', '/api/status', 200, {
        'infrastructure': {'total': 3, 'online': 2},
        'domains': {'valid': 5, 'expiring': 1},
        'certificates': {'valid': 2, 'expiring': 0},
        'services': {'down': 4},
      });
    final s = await _api(a).status();
    expect(s.agentsTotal, 3);
    expect(s.agentsOnline, 2);
    expect(s.domainsExpiring, 1);
    expect(s.servicesDown, 4);
  });

  test('createRemoteTicket：带/不带凭据的 body 形状', () async {
    final a = MockAdapter()
      ..on('POST', '/api/remote/tickets', 200,
          {'ticket': 'tk-1', 'expires_at': '2026-09-22T00:00:00Z'})
      ..on('POST', '/api/remote/tickets', 200, {'ticket': 'tk-2'});
    final api = _api(a);

    final t1 = await api.createRemoteTicket(
        agentId: 'ag-1', host: 'h', port: 22,
        username: 'root', password: 'pw');
    expect(t1.ticket, 'tk-1');
    expect((a.requests['POST /api/remote/tickets'] as Map)['data'], {
      'agent_id': 'ag-1',
      'host': 'h',
      'port': 22,
      'protocol': 'ssh',
      'username': 'root',
      'password': 'pw',
    });

    final t2 = await api.createRemoteTicket(agentId: 'ag-1', host: 'h', port: 22);
    expect(t2.expiresAt, '');
    final body2 = (a.requests['POST /api/remote/tickets'] as Map)['data']
        as Map<String, dynamic>;
    expect(body2.containsKey('username'), isFalse);
    expect(body2.containsKey('password'), isFalse);
  });

  test('stacks：列表 + info 解析（info null 安全）', () async {
    final a = MockAdapter()
      ..on('GET', '/api/stacks/agents/ag-1', 200, {
        'stacks': [
          {
            'agentId': 'ag-1',
            'agentName': 'docker-1',
            'name': 'blog',
            'running': 2,
            'total': 2,
            'lastAction': 'up',
            'lastStatus': 'success',
            'lastDeployedAt': 1758586800,
            'online': true,
          },
        ],
        'info': {'dir': '/opt/stacks', 'dirWritable': true},
      });
    final r = await _api(a).stacks('ag-1');
    expect(r.stacks, hasLength(1));
    expect(r.stacks.first.name, 'blog');
    expect(r.info!.dirWritable, isTrue);

    final b = MockAdapter()
      ..on('GET', '/api/stacks/agents/ag-2', 200, {'stacks': [], 'info': null});
    final r2 = await _api(b).stacks('ag-2');
    expect(r2.stacks, isEmpty);
    expect(r2.info, isNull);
  });

  test('stackAction：白名单外抛 ArgumentError', () async {
    final a = MockAdapter();
    expect(() => _api(a).stackAction('ag-1', 'blog', 'remove'),
        throwsArgumentError);
    expect(() => _api(a).stackAction('ag-1', 'blog', 'save'),
        throwsArgumentError);
    expect(a.requests, isEmpty);
  });

  test('stackAction：POST 路径与 taskId 解析', () async {
    final a = MockAdapter()
      ..on('POST', '/api/stacks/agents/ag-1/blog/restart', 200,
          {'taskId': 'tk-9', 'status': 'started'})
      ..on('POST', '/api/stacks/agents/ag-1/blog/pull', 200, <String, dynamic>{});
    final api = _api(a);
    expect(await api.stackAction('ag-1', 'blog', 'restart'), 'tk-9');
    // a missing taskId falls back to the empty string
    expect(await api.stackAction('ag-1', 'blog', 'pull'), '');
    expect(a.requests.containsKey('POST /api/stacks/agents/ag-1/blog/restart'),
        isTrue);
    expect(a.requests.containsKey('POST /api/stacks/agents/ag-1/blog/pull'),
        isTrue);
  });

  test('stackTask/stackCompose：GET 路径与解析', () async {
    final a = MockAdapter()
      ..on('GET', '/api/stacks/agents/ag-1/tasks/tk-9', 200,
          {'id': 'tk-9', 'stack': 'blog', 'action': 'up', 'status': 'failed', 'log': 'x', 'startedAt': 1, 'finishedAt': 2})
      ..on('GET', '/api/stacks/agents/ag-1/blog/compose', 200, {
        'name': 'blog',
        'compose': 'services: {}',
        'env': 'A=1',
        'composeFile': '/opt/stacks/blog/compose.yml',
        'modifiedAt': 1758586800,
      });
    final api = _api(a);
    final t = await api.stackTask('ag-1', 'tk-9');
    expect(t.done, isTrue);
    expect(t.action, 'up');
    final c = await api.stackCompose('ag-1', 'blog');
    expect(c.env, 'A=1');
  });

  test('smartStatus：GET 路径与裸 map 解析', () async {
    final a = MockAdapter()
      ..on('GET', '/api/agents/ag-1/smart/status', 200, {
        'available': true,
        'devices': [
          {'name': 'sda', 'health': 'passed', 'temperatureC': 36},
        ],
      });
    final r = await _api(a).smartStatus('ag-1');
    expect(r.available, isTrue);
    expect(r.devices.single.health, 'passed');
    expect(a.requests.containsKey('GET /api/agents/ag-1/smart/status'), isTrue);
  });

  test('nasStatus/nasConfig：GET 路径与解析', () async {
    final a = MockAdapter()
      ..on('GET', '/api/agents/ag-1/nas/status', 200, {
        'available': true,
        'source': 'linux',
        'pools': [
          {'name': 'md0', 'kind': 'mdadm', 'state': 'healthy',
           'totalGB': 2, 'usedGB': 1, 'devices': ['sda1'], 'detail': '',
           'host': ''},
        ],
        'mounts': [],
        'shares': [],
      })
      ..on('GET', '/api/nas/config', 200,
          {'scan_interval_seconds': 1800, 'usage_warn_percent': 75});
    final api = _api(a);
    final s = await api.nasStatus('ag-1');
    expect(s.available, isTrue);
    expect(s.pools.single.kind, 'mdadm');
    final cfg = await api.nasConfig();
    expect(cfg.usageWarnPercent, 75);
    expect(a.requests.containsKey('GET /api/agents/ag-1/nas/status'), isTrue);
    expect(a.requests.containsKey('GET /api/nas/config'), isTrue);
  });

  test('overlayStatus：GET 路径与解析', () async {
    final a = MockAdapter()
      ..on('GET', '/api/agents/ag-1/overlay/status', 200, {
        'tools': [
          {'tool': 'zerotier', 'status': 'ok'},
        ],
      });
    final r = await _api(a).overlayStatus('ag-1');
    expect(r.tools.single.tool, 'zerotier');
    expect(a.requests.containsKey('GET /api/agents/ag-1/overlay/status'),
        isTrue);
  });
}
