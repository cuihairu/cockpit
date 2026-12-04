import 'package:dio/dio.dart';

import 'client.dart';

import '../models/models.dart';

/// Paginated response wrapper: data + pagination.total.

/// M1 endpoint wrappers. Response shapes align one-by-one with web `services/api.ts`:
/// `/agents` is a bare array, `/alerts` is wrapped in `{data}`, Docker goes through the `/docker/agents/{id}` proxy.
class CockpitApi {
  CockpitApi(this.client);

  final ApiClient client;

  Future<LoginResponse> login(String username, String password) async {
    final r = await client.dio.post<Map<String, dynamic>>('/api/auth/login',
        data: {'username': username, 'password': password},
        options: Options(extra: {'skipAuth': true}));
    return LoginResponse.fromJson(r.data!);
  }

  Future<TotpVerifyResponse> verifyTotp(String code, String tmpToken) async {
    final r = await client.dio.post<Map<String, dynamic>>(
        '/api/auth/totp/verify',
        data: {'code': code, 'tmp_token': tmpToken},
        options: Options(extra: {'skipAuth': true}));
    return TotpVerifyResponse.fromJson(r.data!);
  }

  Future<List<Agent>> agents() async {
    final r = await client.dio.get<List<dynamic>>('/api/agents');
    return r.data!.map((e) => Agent.fromJson(e as Map<String, dynamic>)).toList();
  }

  Future<List<Alert>> alerts() async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/alerts');
    final data = r.data!['data'] as List<dynamic>? ?? [];
    return data.map((e) => Alert.fromJson(e as Map<String, dynamic>)).toList();
  }

  Future<void> readAllAlerts() =>
      client.dio.put('/api/alerts/read-all');

  Future<List<ContainerInfo>> containers(String agentId) async {
    final r = await client.dio.get<List<dynamic>>(
        '/api/docker/agents/$agentId/containers',
        queryParameters: {'all': true});
    return r.data!
        .map((e) => ContainerInfo.fromJson(e as Map<String, dynamic>))
        .toList();
  }

  Future<void> containerAction(
      String agentId, String containerId, String action) async {
    final allowed = ['start', 'stop', 'restart', 'pause', 'unpause'];
    if (!allowed.contains(action)) {
      throw ArgumentError('unsupported container action: $action');
    }
    await client.dio
        .post('/api/docker/agents/$agentId/containers/$containerId/$action');
  }
}

class AuditLogsPage {
  final List<AuditLog> data;
  final int total;

  AuditLogsPage({required this.data, required this.total});
}

extension AuditApi on CockpitApi {
  /// GET /api/admin/audit/logs?page=&page_size=
  Future<AuditLogsPage> auditLogs({int page = 1, int pageSize = 20}) async {
    final r = await client.dio.get<Map<String, dynamic>>('/api/admin/audit/logs',
        queryParameters: {'page': page, 'page_size': pageSize});
    final d = r.data!;
    final data = (d['data'] as List<dynamic>? ?? [])
        .map((e) => AuditLog.fromJson(e as Map<String, dynamic>))
        .toList();
    final total =
        ((d['pagination'] as Map<String, dynamic>?)?['total'] as num?)?.toInt() ?? 0;
    return AuditLogsPage(data: data, total: total);
  }
}

extension ResourceApi on CockpitApi {
  /// GET /api/status (dashboard aggregation).
  Future<StatusSummary> status() async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/status');
    return StatusSummary.fromJson(r.data!);
  }

  Future<List<Domain>> domains() async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/resources/domains');
    final data = r.data!['data'] as List<dynamic>? ?? [];
    return data.map((e) => Domain.fromJson(e as Map<String, dynamic>)).toList();
  }

  Future<List<Certificate>> certificates() async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/resources/certificates');
    final data = r.data!['data'] as List<dynamic>? ?? [];
    return data
        .map((e) => Certificate.fromJson(e as Map<String, dynamic>))
        .toList();
  }
}

extension BackupApi on CockpitApi {
  /// GET /api/backups/configs → {configs}
  Future<List<BackupConfig>> backupConfigs() async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/backups/configs');
    final data = r.data!['configs'] as List<dynamic>? ?? [];
    return data
        .map((e) => BackupConfig.fromJson(e as Map<String, dynamic>))
        .toList();
  }

  /// GET /api/backups/runs?limit=N → {runs}
  Future<List<BackupRun>> backupRuns({int limit = 5}) async {
    final r = await client.dio.get<Map<String, dynamic>>('/api/backups/runs',
        queryParameters: {'limit': limit});
    final data = r.data!['runs'] as List<dynamic>? ?? [];
    return data
        .map((e) => BackupRun.fromJson(e as Map<String, dynamic>))
        .toList();
  }

  /// POST /api/backups/configs/{id}/run -> {status} (manually trigger once).
  Future<String> runBackup(int configId) async {
    final r = await client.dio
        .post<Map<String, dynamic>>('/api/backups/configs/$configId/run');
    return r.data?['status'] as String? ?? '';
  }
}

extension CronApi on CockpitApi {
  /// GET /api/agents/{id}/cron/jobs (cockpit jobs + raw external entries).
  Future<CronJobsResult> cronJobs(String agentId) async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/agents/$agentId/cron/jobs');
    return CronJobsResult.fromJson(r.data!);
  }
}

extension FilesApi on CockpitApi {
  /// POST /api/agents/{id}/files/list -- list the direct entries of a directory (mobile read-only browsing).
  Future<FileListResult> listFiles(String agentId, String dir) async {
    final r = await client.dio.post<Map<String, dynamic>>(
        '/api/agents/$agentId/files/list',
        data: {'dir': dir});
    return FileListResult.fromJson(r.data!);
  }
}


extension ProxyApi on CockpitApi {
  /// GET /api/agents/{id}/proxy/status -- reverse-proxy backend overview.
  Future<ProxyStatus> proxyStatus(String agentId) async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/agents/$agentId/proxy/status');
    return ProxyStatus.fromJson(r.data!);
  }

  /// GET /api/agents/{id}/proxy/sites -- site list (trimmed version, no tls/extra).
  Future<List<ProxySite>> proxySites(String agentId) async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/agents/$agentId/proxy/sites');
    final data = r.data!['sites'] as List<dynamic>? ?? [];
    return data
        .map((e) => ProxySite.fromJson(e as Map<String, dynamic>))
        .toList();
  }

  /// GET /api/agents/{id}/proxy/sites/{name} -- site details + full rendered config.
  Future<ProxySiteDetail> proxySite(String agentId, String name) async {
    final r = await client.dio.get<Map<String, dynamic>>(
        '/api/agents/$agentId/proxy/sites/$name');
    return ProxySiteDetail.fromJson(r.data!);
  }

  /// PUT /api/agents/{id}/proxy/sites/{name} -- apply a site.
  /// The body is a complete ProxySite; **the URL name and the body name must match** (on the Go side
  /// `payload.Name != name` means 400 `site name in URL and body must match`).
  Future<ProxyApplyResult> applyProxySite(
      String agentId, String name, Map<String, dynamic> body) async {
    final r = await client.dio.put<Map<String, dynamic>>(
        '/api/agents/$agentId/proxy/sites/$name',
        data: body);
    return ProxyApplyResult.fromJson(r.data!);
  }

  /// DELETE /api/agents/{id}/proxy/sites/{name} -- delete a site.
  Future<void> deleteProxySite(String agentId, String name) async {
    await client.dio.delete('/api/agents/$agentId/proxy/sites/$name');
  }
}

extension StackApi on CockpitApi {
  /// GET /api/stacks/agents/{id} -- single agent stack list + directory self-check info.
  Future<StacksResult> stacks(String agentId) async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/stacks/agents/$agentId');
    return StacksResult.fromJson(r.data!);
  }

  /// GET /api/stacks/agents/{id}/{name}/compose -- compose/.env read-only preview.
  Future<StackCompose> stackCompose(String agentId, String name) async {
    final r = await client.dio.get<Map<String, dynamic>>(
        '/api/stacks/agents/$agentId/$name/compose');
    return StackCompose.fromJson(r.data!);
  }

  /// GET /api/stacks/agents/{id}/tasks/{taskId} -- async task status polling.
  Future<StackTask> stackTask(String agentId, String taskId) async {
    final r = await client.dio.get<Map<String, dynamic>>(
        '/api/stacks/agents/$agentId/tasks/$taskId');
    return StackTask.fromJson(r.data!);
  }

  /// POST /api/stacks/agents/{id}/{name}/{action} -- up/down/restart/pull,
  /// returns taskId (empty string = agent did not return a task id); the terminal state is polled by stackTask.
  /// The allow-list mirrors the server routing surface; compose editing and remove are left to the desktop client.
  Future<String> stackAction(String agentId, String name, String action) async {
    const allowed = ['up', 'down', 'restart', 'pull'];
    if (!allowed.contains(action)) {
      throw ArgumentError('unsupported stack action: $action');
    }
    final r = await client.dio.post<Map<String, dynamic>>(
        '/api/stacks/agents/$agentId/$name/$action');
    return r.data?['taskId'] as String? ?? '';
  }
}

/// SMART disk health (per-agent read-only, server pure passthrough -- response is a bare map with no wrapper).
extension SmartApi on CockpitApi {
  Future<SmartStatus> smartStatus(String agentId) async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/agents/$agentId/smart/status');
    return SmartStatus.fromJson(r.data!);
  }
}

/// NAS storage observability (per-agent snapshot + global inspection config read-only).
extension NasApi on CockpitApi {
  Future<NasStatus> nasStatus(String agentId) async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/agents/$agentId/nas/status');
    return NasStatus.fromJson(r.data!);
  }

  /// GET /api/nas/config -- mount capacity red-highlight threshold (usage_warn_percent).
  Future<NasConfig> nasConfig() async {
    final r = await client.dio.get<Map<String, dynamic>>('/api/nas/config');
    return NasConfig.fromJson(r.data!);
  }
}

/// Overlay/network observability (per-agent read-only snapshot).
extension OverlayApi on CockpitApi {
  Future<OverlayStatus> overlayStatus(String agentId) async {
    final r = await client.dio
        .get<Map<String, dynamic>>('/api/agents/$agentId/overlay/status');
    return OverlayStatus.fromJson(r.data!);
  }
}

extension RemoteApi on CockpitApi {
  /// POST /api/remote/tickets -- exchange for a terminal WS subprotocol ticket (body snake_case aligned with web).
  Future<RemoteTicket> createRemoteTicket({
    required String agentId,
    required String host,
    required int port,
    String? username,
    String? password,
  }) async {
    final r = await client.dio.post<Map<String, dynamic>>('/api/remote/tickets',
        data: {
          'agent_id': agentId,
          'host': host,
          'port': port,
          'protocol': 'ssh',
          'username': ?username,
          'password': ?password,
        });
    return RemoteTicket.fromJson(r.data!);
  }
}
