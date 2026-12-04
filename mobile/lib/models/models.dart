// Data models aligned with the backend Go model json tags.
// Fields follow `internal/storage` serialization as the source of truth; never copy across from memory (see the web-side 8f928baf lesson).

class Capability {
  final String type;
  final String? endpoint;
  final String? version;
  final Map<String, dynamic>? metadata;

  Capability({required this.type, this.endpoint, this.version, this.metadata});

  factory Capability.fromJson(Map<String, dynamic> j) => Capability(
        type: j['type'] as String,
        endpoint: j['endpoint'] as String?,
        version: j['version'] as String?,
        metadata: j['metadata'] as Map<String, dynamic>?,
      );
}

/// Aligned with storage.Agent: region/zone are top-level optional fields.
class Agent {
  final String id;
  final String? region;
  final String? zone;
  final List<Capability> capabilities;
  final String hostname;
  final String ip;
  final String status; // online / offline
  final String lastSeen; // RFC3339

  Agent({
    required this.id,
    this.region,
    this.zone,
    required this.capabilities,
    required this.hostname,
    required this.ip,
    required this.status,
    required this.lastSeen,
  });

  bool get online => status == 'online';
  bool get hasDocker => capabilities.any((c) => c.type.startsWith('docker'));
  bool get hasCron => capabilities.any((c) => c.type == 'cron');
  bool get hasFile => capabilities.any((c) => c.type == 'file');
  bool get hasProxy => capabilities.any(
      (c) => c.type == 'nginx-proxy' || c.type == 'traefik-proxy');

  /// stacks uses the same capability gate as containers (docker / docker-api, aligned with server requireStackAgent).
  bool get hasStacks => hasDocker;

  /// SMART uses the same criterion as the web Disk page: hardware-monitor and metadata.smart already probed
  /// (detector/hardware.go only sets smart=true when hasSmartctl is present).
  bool get hasSmart => capabilities.any(
      (c) => c.type == 'hardware-monitor' && c.metadata?['smart'] == true);

  /// NAS storage observability capability (agent.go DetectNas, no metadata).
  bool get hasNas => capabilities.any((c) => c.type == 'nas');

  /// Overlay/network observability capability (detector/overlay.go, any of the four tools available).
  bool get hasOverlay => capabilities.any((c) => c.type == 'overlay');

  /// The SSH service inside the remote-services capability (only returned when the agent reports running).
  SshService? get sshService {
    for (final c in capabilities) {
      if (c.type != 'remote-services') continue;
      final m = c.metadata;
      if (m == null) continue;
      final ssh = m['ssh'];
      if (ssh is! Map<String, dynamic>) continue;
      final running = ssh['running'] == true;
      final port = (ssh['port'] as num?)?.toInt() ?? 0;
      if (!running || port <= 0) continue;
      return SshService(
        host: ssh['host'] as String? ?? ip,
        port: port,
      );
    }
    return null;
  }


  factory Agent.fromJson(Map<String, dynamic> j) => Agent(
        id: j['id'] as String,
        region: j['region'] as String?,
        zone: j['zone'] as String?,
        capabilities: (j['capabilities'] as List<dynamic>? ?? [])
            .map((e) => Capability.fromJson(e as Map<String, dynamic>))
            .toList(),
        hostname: j['hostname'] as String? ?? '',
        ip: j['ip'] as String? ?? '',
        status: j['status'] as String? ?? 'offline',
        lastSeen: j['lastSeen'] as String? ?? '',
      );
}

/// Aligned with web services/api.ts Alert (backend alert table).
class Alert {
  final String id;
  final String type; // info / warning / error / success
  final String title;
  final String message;
  final String? resourceId;
  final String? resourceType;
  final String createdAt;
  final bool read;

  Alert({
    required this.id,
    required this.type,
    required this.title,
    required this.message,
    this.resourceId,
    this.resourceType,
    required this.createdAt,
    required this.read,
  });

  factory Alert.fromJson(Map<String, dynamic> j) => Alert(
        id: j['id'] as String,
        type: j['type'] as String? ?? 'info',
        title: j['title'] as String? ?? '',
        message: j['message'] as String? ?? '',
        resourceId: j['resource_id'] as String?,
        resourceType: j['resource_type'] as String?,
        createdAt: j['created_at'] as String? ?? '',
        read: j['read'] as bool? ?? false,
      );
}

/// Aligned with internal/docker ContainerInfo: Go capitalized-acronym naming, Created is Unix seconds.
class ContainerInfo {
  final String id;
  final String name;
  final String image;
  final String state; // running / paused / exited / created
  final String status; // human-readable status string, e.g. "Up 2 hours"
  final int created;

  ContainerInfo({
    required this.id,
    required this.name,
    required this.image,
    required this.state,
    required this.status,
    required this.created,
  });

  factory ContainerInfo.fromJson(Map<String, dynamic> j) => ContainerInfo(
        id: j['ID'] as String? ?? '',
        name: j['Name'] as String? ?? '',
        image: j['Image'] as String? ?? '',
        state: j['State'] as String? ?? '',
        status: j['Status'] as String? ?? '',
        created: (j['Created'] as num?)?.toInt() ?? 0,
      );
}

/// Aligned with the POST /api/auth/login response: carries tmp_token for the second verification step when requires_totp is set.
class LoginResponse {
  final String? token;
  final int? expiresAt;
  final String userId;
  final String username;
  final String? role;
  final bool requiresTotp;
  final String? tmpToken;

  LoginResponse({
    this.token,
    this.expiresAt,
    required this.userId,
    required this.username,
    this.role,
    required this.requiresTotp,
    this.tmpToken,
  });

  factory LoginResponse.fromJson(Map<String, dynamic> j) => LoginResponse(
        token: j['token'] as String?,
        expiresAt: (j['expires_at'] as num?)?.toInt(),
        userId: j['user_id'] as String? ?? '',
        username: j['username'] as String? ?? '',
        role: j['role'] as String?,
        requiresTotp: j['requires_totp'] as bool? ?? false,
        tmpToken: j['tmp_token'] as String?,
      );
}

/// Aligned with the POST /api/auth/totp/verify response.
class TotpVerifyResponse {
  final String token;
  final int expiresAt;
  final String userId;
  final String username;
  final String role;

  TotpVerifyResponse({
    required this.token,
    required this.expiresAt,
    required this.userId,
    required this.username,
    required this.role,
  });

  factory TotpVerifyResponse.fromJson(Map<String, dynamic> j) =>
      TotpVerifyResponse(
        token: j['token'] as String,
        expiresAt: (j['expires_at'] as num?)?.toInt() ?? 0,
        userId: j['user_id'] as String? ?? '',
        username: j['username'] as String? ?? '',
        role: j['role'] as String? ?? '',
      );
}

/// Aligned with GET /api/admin/audit/logs rows (same snake_case as web AuditLog).
class AuditLog {
  final int id;
  final String userId;
  final String username;
  final String action;
  final String resource;
  final String resourceId;
  final String details;
  final String ip;
  final String status;
  final String createdAt;

  AuditLog({
    required this.id,
    required this.userId,
    required this.username,
    required this.action,
    required this.resource,
    required this.resourceId,
    required this.details,
    required this.ip,
    required this.status,
    required this.createdAt,
  });

  factory AuditLog.fromJson(Map<String, dynamic> j) => AuditLog(
        id: (j['id'] as num).toInt(),
        userId: j['user_id'] as String? ?? '',
        username: j['username'] as String? ?? '',
        action: j['action'] as String? ?? '',
        resource: j['resource'] as String? ?? '',
        resourceId: j['resource_id'] as String? ?? '',
        details: j['details'] as String? ?? '',
        ip: j['ip'] as String? ?? '',
        status: j['status'] as String? ?? '',
        createdAt: j['created_at'] as String? ?? '',
      );
}

/// Aligned with web Domain: status/daysRemaining are computed by the backend; the frontend does not recompute them.
class Domain {
  final String id;
  final String name;
  final String registrar;
  final String expiryDate;
  final bool autoRenew;
  final String dnsProvider;
  final String status; // valid / expiring / expired / empty = unknown

  Domain({
    required this.id,
    required this.name,
    required this.registrar,
    required this.expiryDate,
    required this.autoRenew,
    required this.dnsProvider,
    required this.status,
  });

  factory Domain.fromJson(Map<String, dynamic> j) => Domain(
        id: j['id'] as String,
        name: j['name'] as String? ?? '',
        registrar: j['registrar'] as String? ?? '',
        expiryDate: j['expiryDate'] as String? ?? '',
        autoRenew: j['autoRenew'] as bool? ?? false,
        dnsProvider: j['dnsProvider'] as String? ?? '',
        status: j['status'] as String? ?? '',
      );
}

/// Aligned with web Certificate (mobile display subset).
class Certificate {
  final String id;
  final String commonName;
  final String type;
  final String expiryDate;
  final bool autoRenew;
  final String? acmeProvider;
  final int? daysRemaining;
  final String status; // valid / expiring / expired / empty = unknown

  Certificate({
    required this.id,
    required this.commonName,
    required this.type,
    required this.expiryDate,
    required this.autoRenew,
    this.acmeProvider,
    this.daysRemaining,
    required this.status,
  });

  factory Certificate.fromJson(Map<String, dynamic> j) => Certificate(
        id: j['id'] as String,
        commonName: j['commonName'] as String? ?? '',
        type: j['type'] as String? ?? '',
        expiryDate: j['expiryDate'] as String? ?? '',
        autoRenew: j['autoRenew'] as bool? ?? false,
        acmeProvider: j['acmeProvider'] as String?,
        daysRemaining: (j['daysRemaining'] as num?)?.toInt(),
        status: j['status'] as String? ?? '',
      );
}

/// Aligned with the GET /api/status aggregation (four groups of dashboard counts).
class StatusSummary {
  final int agentsTotal;
  final int agentsOnline;
  final int domainsValid;
  final int domainsExpiring;
  final int certsValid;
  final int certsExpiring;
  final int servicesDown;

  StatusSummary({
    required this.agentsTotal,
    required this.agentsOnline,
    required this.domainsValid,
    required this.domainsExpiring,
    required this.certsValid,
    required this.certsExpiring,
    required this.servicesDown,
  });

  factory StatusSummary.fromJson(Map<String, dynamic> j) {
    final infra = j['infrastructure'] as Map<String, dynamic>? ?? {};
    final domains = j['domains'] as Map<String, dynamic>? ?? {};
    final certs = j['certificates'] as Map<String, dynamic>? ?? {};
    final services = j['services'] as Map<String, dynamic>? ?? {};
    return StatusSummary(
      agentsTotal: (infra['total'] as num?)?.toInt() ?? 0,
      agentsOnline: (infra['online'] as num?)?.toInt() ?? 0,
      domainsValid: (domains['valid'] as num?)?.toInt() ?? 0,
      domainsExpiring: (domains['expiring'] as num?)?.toInt() ?? 0,
      certsValid: (certs['valid'] as num?)?.toInt() ?? 0,
      certsExpiring: (certs['expiring'] as num?)?.toInt() ?? 0,
      servicesDown: (services['down'] as num?)?.toInt() ?? 0,
    );
  }
}

/// Aligned with web BackupConfig (agent-side backup task).
class BackupConfig {
  final int id;
  final String agentId;
  final String name;
  final List<String> sources;
  final String schedule; // manual / daily@HH:mm / every:Nh
  final bool enabled;
  final String lastStatus; // "" / running / success / failed
  final int lastRunAt; // unix seconds
  final int nextRunAt; // always 0 for manual

  BackupConfig({
    required this.id,
    required this.agentId,
    required this.name,
    required this.sources,
    required this.schedule,
    required this.enabled,
    required this.lastStatus,
    required this.lastRunAt,
    required this.nextRunAt,
  });

  factory BackupConfig.fromJson(Map<String, dynamic> j) => BackupConfig(
        id: (j['id'] as num).toInt(),
        agentId: j['agent_id'] as String? ?? '',
        name: j['name'] as String? ?? '',
        sources: (j['sources'] as List<dynamic>? ?? [])
            .map((e) => e as String)
            .toList(),
        schedule: j['schedule'] as String? ?? 'manual',
        enabled: j['enabled'] as bool? ?? false,
        lastStatus: j['last_status'] as String? ?? '',
        lastRunAt: (j['last_run_at'] as num?)?.toInt() ?? 0,
        nextRunAt: (j['next_run_at'] as num?)?.toInt() ?? 0,
      );
}

/// Aligned with web BackupRun (camelCase, empty remoteStatus = offsite replication not enabled).
class BackupRun {
  final int id;
  final int configId;
  final String status; // running / success / failed / timeout
  final int size;
  final String error;
  final String remoteStatus; // "" / ok / failed
  final int startedAt; // unix seconds
  final int finishedAt; // unix seconds

  BackupRun({
    required this.id,
    required this.configId,
    required this.status,
    required this.size,
    required this.error,
    required this.remoteStatus,
    required this.startedAt,
    required this.finishedAt,
  });

  factory BackupRun.fromJson(Map<String, dynamic> j) => BackupRun(
        id: (j['id'] as num).toInt(),
        configId: (j['configId'] as num?)?.toInt() ?? 0,
        status: j['status'] as String? ?? '',
        size: (j['size'] as num?)?.toInt() ?? 0,
        error: j['error'] as String? ?? '',
        remoteStatus: j['remoteStatus'] as String? ?? '',
        startedAt: (j['startedAt'] as num?)?.toInt() ?? 0,
        finishedAt: (j['finishedAt'] as num?)?.toInt() ?? 0,
      );
}

/// Aligned with web CronJob (jobs owned by cockpit, next_run unix seconds optional).
class CronJob {
  final String name;
  final String schedule;
  final String command;
  final bool enabled;
  final int nextRun; // 0 or absent = unknown

  CronJob({
    required this.name,
    required this.schedule,
    required this.command,
    required this.enabled,
    required this.nextRun,
  });

  factory CronJob.fromJson(Map<String, dynamic> j) => CronJob(
        name: j['name'] as String? ?? '',
        schedule: j['schedule'] as String? ?? '',
        command: j['command'] as String? ?? '',
        enabled: j['enabled'] as bool? ?? false,
        nextRun: (j['next_run'] as num?)?.toInt() ?? 0,
      );
}

/// Aligned with web CronJobsResult: jobs + raw external entries (read-only).
class CronJobsResult {
  final List<CronJob> jobs;
  final String external;

  CronJobsResult({required this.jobs, required this.external});

  factory CronJobsResult.fromJson(Map<String, dynamic> j) =>
      CronJobsResult(
        jobs: (j['jobs'] as List<dynamic>? ?? [])
            .map((e) => CronJob.fromJson(e as Map<String, dynamic>))
            .toList(),
        external: j['external'] as String? ?? '',
      );
}

/// Aligned with web FileEntry (isDir/isSymlink/mtime unix seconds; uid/gid may be absent on older agents).
class FileEntry {
  final String name;
  final int size;
  final String mode; // octal permission string, e.g. "0644"
  final int uid;
  final int gid;
  final int mtime;
  final bool isDir;
  final bool isSymlink;
  final String target;

  FileEntry({
    required this.name,
    required this.size,
    required this.mode,
    required this.uid,
    required this.gid,
    required this.mtime,
    required this.isDir,
    required this.isSymlink,
    required this.target,
  });

  factory FileEntry.fromJson(Map<String, dynamic> j) => FileEntry(
        name: j['name'] as String? ?? '',
        size: (j['size'] as num?)?.toInt() ?? 0,
        mode: j['mode'] as String? ?? '',
        uid: (j['uid'] as num?)?.toInt() ?? -1,
        gid: (j['gid'] as num?)?.toInt() ?? -1,
        mtime: (j['mtime'] as num?)?.toInt() ?? 0,
        isDir: j['isDir'] as bool? ?? false,
        isSymlink: j['isSymlink'] as bool? ?? false,
        target: j['target'] as String? ?? '',
      );
}

/// POST files/list response: {dir, entries}.
class FileListResult {
  final String dir;
  final List<FileEntry> entries;

  FileListResult({required this.dir, required this.entries});

  factory FileListResult.fromJson(Map<String, dynamic> j) => FileListResult(
        dir: j['dir'] as String? ?? '',
        entries: (j['entries'] as List<dynamic>? ?? [])
            .map((e) => FileEntry.fromJson(e as Map<String, dynamic>))
            .toList(),
      );
}


/// The SSH service endpoint usable from Workbench remote-services.
class SshService {
  final String host;
  final int port;

  SshService({required this.host, required this.port});
}

/// POST /api/remote/tickets response (expires_at is an ISO string, not parsed on mobile).
class RemoteTicket {
  final String ticket;
  final String expiresAt;

  RemoteTicket({required this.ticket, required this.expiresAt});

  factory RemoteTicket.fromJson(Map<String, dynamic> j) => RemoteTicket(
        ticket: j['ticket'] as String? ?? '',
        expiresAt: j['expires_at'] as String? ?? '',
      );
}


/// Aligned with agent proxy.status (output of nginx_provider.go / traefik_provider.go).
/// backend may be absent on older agents -- falls back to nginx.
class ProxyStatus {
  final String? backend;
  final bool installed;
  final String version;
  final String confDir;
  final int siteCount;
  final String reloadMode;

  ProxyStatus({
    this.backend,
    required this.installed,
    required this.version,
    required this.confDir,
    required this.siteCount,
    required this.reloadMode,
  });

  factory ProxyStatus.fromJson(Map<String, dynamic> j) => ProxyStatus(
        backend: j['backend'] as String?,
        installed: j['installed'] as bool? ?? false,
        version: j['version'] as String? ?? '',
        confDir: j['confDir'] as String? ?? '',
        siteCount: (j['siteCount'] as num?)?.toInt() ?? 0,
        reloadMode: j['reloadMode'] as String? ?? '',
      );

  bool get isTraefik => backend == 'traefik';

  /// Matches the web status-card copy: systemctl / hot reload (file provider) / nginx -s reload.
  String get reloadModeLabel {
    switch (reloadMode) {
      case 'systemctl':
        return 'systemctl';
      case 'hot':
        return '热加载（file provider）';
      default:
        return 'nginx -s reload';
    }
  }
}

/// Aligned with agent ProxySite (json tags are camelCase).
/// The list response is a trimmed version (no tlsCert/tlsKey/extra); details/cert paths must go through site.get.
class ProxySite {
  final String name;
  final List<String> serverNames;
  final String upstream;
  final String scheme;
  final String? tlsCert;
  final String? tlsKey;
  final bool websocket;
  final String extra;

  ProxySite({
    required this.name,
    required this.serverNames,
    required this.upstream,
    required this.scheme,
    this.tlsCert,
    this.tlsKey,
    required this.websocket,
    required this.extra,
  });

  factory ProxySite.fromJson(Map<String, dynamic> j) => ProxySite(
        name: j['name'] as String? ?? '',
        serverNames: (j['serverNames'] as List<dynamic>? ?? [])
            .map((e) => e as String? ?? '')
            .where((e) => e.isNotEmpty)
            .toList(),
        upstream: j['upstream'] as String? ?? '',
        scheme: j['scheme'] as String? ?? 'http',
        tlsCert: j['tlsCert'] as String?,
        tlsKey: j['tlsKey'] as String?,
        websocket: j['websocket'] as bool? ?? false,
        extra: j['extra'] as String? ?? '',
      );

  /// PUT body (json keys aligned with the Go proxySitePayload tags).
  /// Project convention: write operations hand-assemble the map in endpoints; this assembly method keeps the fields from a single source.
  Map<String, dynamic> toPayload() => {
        'name': name,
        'serverNames': serverNames,
        'upstream': upstream,
        'scheme': scheme,
        if (tlsCert != null && tlsCert!.isNotEmpty) 'tlsCert': tlsCert,
        if (tlsKey != null && tlsKey!.isNotEmpty) 'tlsKey': tlsKey,
        'websocket': websocket,
        if (extra.isNotEmpty) 'extra': extra,
      };
}

/// Aligned with the proxy.site.get response: {name, site, content}.
class ProxySiteDetail {
  final String name;
  final ProxySite site;
  final String content;

  ProxySiteDetail({
    required this.name,
    required this.site,
    required this.content,
  });

  factory ProxySiteDetail.fromJson(Map<String, dynamic> j) => ProxySiteDetail(
        name: j['name'] as String? ?? '',
        site: ProxySite.fromJson(j['site'] as Map<String, dynamic>? ?? {}),
        content: j['content'] as String? ?? '',
      );
}

/// Aggregate of the proxy page's concurrent fetches (status + sites).
class ProxyViewData {
  final ProxyStatus status;
  final List<ProxySite> sites;

  ProxyViewData({required this.status, required this.sites});
}

/// PUT proxy/sites/{name} response: {name, file} (file = snippet file basename).
class ProxyApplyResult {
  final String name;
  final String file;

  ProxyApplyResult({required this.name, required this.file});

  factory ProxyApplyResult.fromJson(Map<String, dynamic> j) => ProxyApplyResult(
        name: j['name'] as String? ?? '',
        file: j['file'] as String? ?? '',
      );
}

/// Aligned with web StackView (agent stack.list entries + server-side metadata).
/// services details are not shown on mobile and are not modeled.
class StackSummary {
  final String agentId;
  final String agentName;
  final String name;
  final int running;
  final int total;
  final String lastAction; // most recent deploy action, e.g. up / down
  final String lastStatus; // most recent deploy result, e.g. success / failed
  final int lastDeployedAt; // Unix seconds, 0 = no deploy record
  final bool online;

  StackSummary({
    required this.agentId,
    required this.agentName,
    required this.name,
    required this.running,
    required this.total,
    required this.lastAction,
    required this.lastStatus,
    required this.lastDeployedAt,
    required this.online,
  });

  factory StackSummary.fromJson(Map<String, dynamic> j) => StackSummary(
        agentId: j['agentId'] as String? ?? '',
        agentName: j['agentName'] as String? ?? '',
        name: j['name'] as String? ?? '',
        running: (j['running'] as num?)?.toInt() ?? 0,
        total: (j['total'] as num?)?.toInt() ?? 0,
        lastAction: j['lastAction'] as String? ?? '',
        lastStatus: j['lastStatus'] as String? ?? '',
        lastDeployedAt: (j['lastDeployedAt'] as num?)?.toInt() ?? 0,
        online: j['online'] as bool? ?? false,
      );
}

/// Aligned with web StackInfo (agent-side stacks directory self-check, M1.5).
class StackInfo {
  final String dir;
  final bool dirWritable;
  final String? dirError;
  final String? composeVersion;

  StackInfo({
    required this.dir,
    required this.dirWritable,
    this.dirError,
    this.composeVersion,
  });

  factory StackInfo.fromJson(Map<String, dynamic> j) => StackInfo(
        dir: j['dir'] as String? ?? '',
        dirWritable: j['dirWritable'] as bool? ?? true,
        dirError: j['dirError'] as String?,
        composeVersion: j['composeVersion'] as String?,
      );
}

/// Aligned with web StackTask (stack.task.get response; up/down/restart/pull polled asynchronously).
class StackTask {
  final String id;
  final String stack;
  final String action; // up / down / restart / pull / delete
  final String status; // running / success / failed
  final String log;
  final int startedAt; // unix seconds
  final int finishedAt; // unix seconds, 0 = not finished

  StackTask({
    required this.id,
    required this.stack,
    required this.action,
    required this.status,
    required this.log,
    required this.startedAt,
    required this.finishedAt,
  });

  bool get done => status == 'success' || status == 'failed';

  factory StackTask.fromJson(Map<String, dynamic> j) => StackTask(
        id: j['id'] as String? ?? '',
        stack: j['stack'] as String? ?? '',
        action: j['action'] as String? ?? '',
        status: j['status'] as String? ?? '',
        log: j['log'] as String? ?? '',
        startedAt: (j['startedAt'] as num?)?.toInt() ?? 0,
        finishedAt: (j['finishedAt'] as num?)?.toInt() ?? 0,
      );
}

/// Aligned with web StackCompose (stack.file.get response; mobile read-only preview, editing left to desktop).
class StackCompose {
  final String name;
  final String compose;
  final String env;
  final String composeFile; // actual file path on the agent side
  final int modifiedAt; // unix seconds

  StackCompose({
    required this.name,
    required this.compose,
    required this.env,
    required this.composeFile,
    required this.modifiedAt,
  });

  factory StackCompose.fromJson(Map<String, dynamic> j) => StackCompose(
        name: j['name'] as String? ?? '',
        compose: j['compose'] as String? ?? '',
        env: j['env'] as String? ?? '',
        composeFile: j['composeFile'] as String? ?? '',
        modifiedAt: (j['modifiedAt'] as num?)?.toInt() ?? 0,
      );
}

/// GET /api/stacks/agents/{id} response: {stacks, info} (info is null when the fetch fails).
class StacksResult {
  final List<StackSummary> stacks;
  final StackInfo? info;

  StacksResult({required this.stacks, this.info});

  factory StacksResult.fromJson(Map<String, dynamic> j) => StacksResult(
        stacks: (j['stacks'] as List<dynamic>? ?? [])
            .map((e) => StackSummary.fromJson(e as Map<String, dynamic>))
            .toList(),
        info: j['info'] is Map<String, dynamic>
            ? StackInfo.fromJson(j['info'] as Map<String, dynamic>)
            : null,
      );
}

/// SMART disk health (aligned with internal/agent/rpc smart_parse.go smartDevice and
/// web SmartDevice: whitelist fields; numeric values that cannot be fetched are omitempty on the Go side → Dart int?;
/// health ∈ passed / failed / unknown).
class SmartDevice {
  final String name;
  final String model;
  final String serial;
  final int? sizeBytes;
  final String health;
  final int? temperatureC;
  final int? powerOnHours;
  final int? reallocatedSectors;
  final int? pendingSectors;
  final int? mediaErrors;
  final int? percentUsed;
  final String? error;

  SmartDevice({
    required this.name,
    this.model = '',
    this.serial = '',
    this.sizeBytes,
    required this.health,
    this.temperatureC,
    this.powerOnHours,
    this.reallocatedSectors,
    this.pendingSectors,
    this.mediaErrors,
    this.percentUsed,
    this.error,
  });

  factory SmartDevice.fromJson(Map<String, dynamic> j) => SmartDevice(
        name: j['name'] as String? ?? '',
        model: j['model'] as String? ?? '',
        serial: j['serial'] as String? ?? '',
        sizeBytes: (j['sizeBytes'] as num?)?.toInt(),
        health: j['health'] as String? ?? 'unknown',
        temperatureC: (j['temperatureC'] as num?)?.toInt(),
        powerOnHours: (j['powerOnHours'] as num?)?.toInt(),
        reallocatedSectors: (j['reallocatedSectors'] as num?)?.toInt(),
        pendingSectors: (j['pendingSectors'] as num?)?.toInt(),
        mediaErrors: (j['mediaErrors'] as num?)?.toInt(),
        percentUsed: (j['percentUsed'] as num?)?.toInt(),
        error: j['error'] as String?,
      );
}

/// smart.status return (agent-side read-only snapshot, server pure passthrough with no wrapper).
class SmartStatus {
  final bool available;
  final List<SmartDevice> devices;

  SmartStatus({required this.available, required this.devices});

  factory SmartStatus.fromJson(Map<String, dynamic> j) => SmartStatus(
        available: j['available'] as bool? ?? false,
        devices: (j['devices'] as List<dynamic>? ?? [])
            .map((e) => SmartDevice.fromJson(e as Map<String, dynamic>))
            .toList(),
      );
}

/// NAS storage observability (aligned with internal/agent/rpc nas_provider.go and web NasStatus;
/// host is the source device name of a network NAS; empty for local observation).

/// Storage pools / RAID / volume groups.
class NasPool {
  final String name;
  final String kind; // mdadm | zfs | lvm | dsm | truenas | omv
  final String state; // healthy | degraded | resync | failed | unknown
  final double totalGB;
  final double usedGB;
  final List<String> devices;
  final String detail;
  final String host;

  NasPool({
    required this.name,
    required this.kind,
    required this.state,
    required this.totalGB,
    required this.usedGB,
    required this.devices,
    this.detail = '',
    this.host = '',
  });

  factory NasPool.fromJson(Map<String, dynamic> j) => NasPool(
        name: j['name'] as String? ?? '',
        kind: j['kind'] as String? ?? '',
        state: j['state'] as String? ?? 'unknown',
        totalGB: (j['totalGB'] as num?)?.toDouble() ?? 0,
        usedGB: (j['usedGB'] as num?)?.toDouble() ?? 0,
        devices: (j['devices'] as List<dynamic>? ?? [])
            .map((e) => e as String)
            .toList(),
        detail: j['detail'] as String? ?? '',
        host: j['host'] as String? ?? '',
      );
}

/// Local filesystem mount capacity.
class NasMount {
  final String device;
  final String mountPath;
  final String fsType;
  final double totalGB;
  final double usedGB;
  final String host;

  NasMount({
    required this.device,
    required this.mountPath,
    required this.fsType,
    required this.totalGB,
    required this.usedGB,
    this.host = '',
  });

  factory NasMount.fromJson(Map<String, dynamic> j) => NasMount(
        device: j['device'] as String? ?? '',
        mountPath: j['mountPath'] as String? ?? '',
        fsType: j['fsType'] as String? ?? '',
        totalGB: (j['totalGB'] as num?)?.toDouble() ?? 0,
        usedGB: (j['usedGB'] as num?)?.toDouble() ?? 0,
        host: j['host'] as String? ?? '',
      );
}

/// SMB / NFS share exports.
class NasShare {
  final String protocol; // smb | nfs
  final String name;
  final String path;
  final String comment;
  final String hosts;
  final String host;

  NasShare({
    required this.protocol,
    required this.name,
    required this.path,
    this.comment = '',
    this.hosts = '',
    this.host = '',
  });

  factory NasShare.fromJson(Map<String, dynamic> j) => NasShare(
        protocol: j['protocol'] as String? ?? '',
        name: j['name'] as String? ?? '',
        path: j['path'] as String? ?? '',
        comment: j['comment'] as String? ?? '',
        hosts: j['hosts'] as String? ?? '',
        host: j['host'] as String? ?? '',
      );
}

/// nas.status return (unified multi-provider snapshot).
class NasStatus {
  final bool available;
  final String source;
  final List<NasPool> pools;
  final List<NasMount> mounts;
  final List<NasShare> shares;

  NasStatus({
    required this.available,
    required this.source,
    required this.pools,
    required this.mounts,
    required this.shares,
  });

  factory NasStatus.fromJson(Map<String, dynamic> j) => NasStatus(
        available: j['available'] as bool? ?? false,
        source: j['source'] as String? ?? '',
        pools: (j['pools'] as List<dynamic>? ?? [])
            .map((e) => NasPool.fromJson(e as Map<String, dynamic>))
            .toList(),
        mounts: (j['mounts'] as List<dynamic>? ?? [])
            .map((e) => NasMount.fromJson(e as Map<String, dynamic>))
            .toList(),
        shares: (j['shares'] as List<dynamic>? ?? [])
            .map((e) => NasShare.fromJson(e as Map<String, dynamic>))
            .toList(),
      );
}

/// GET /api/nas/config (global inspection config); mobile reads only usage_warn_percent
/// as the mount capacity red-highlight threshold; config editing is left to the desktop client.
class NasConfig {
  final int scanIntervalSeconds;
  final int usageWarnPercent;

  NasConfig({required this.scanIntervalSeconds, required this.usageWarnPercent});

  factory NasConfig.fromJson(Map<String, dynamic> j) => NasConfig(
        scanIntervalSeconds:
            (j['scan_interval_seconds'] as num?)?.toInt() ?? 1800,
        usageWarnPercent: (j['usage_warn_percent'] as num?)?.toInt() ?? 80,
      );
}

/// Overlay/network observability (aligned with internal/agent/rpc overlay_provider.go / overlay_parse.go
/// and web OverlayStatus).

/// Peer nodes (ZT/TS/WG share the same shape across all three sources; whitelist fields).
class OverlayPeer {
  final String id;
  final String name;
  final List<String> virtualIps;
  final String version;
  final int? latencyMs;
  final bool online;
  final String endpoint;
  final String relay;
  final String role;
  final String lastHandshake;

  OverlayPeer({
    required this.id,
    this.name = '',
    required this.virtualIps,
    this.version = '',
    this.latencyMs,
    required this.online,
    this.endpoint = '',
    this.relay = '',
    this.role = '',
    this.lastHandshake = '',
  });

  factory OverlayPeer.fromJson(Map<String, dynamic> j) => OverlayPeer(
        id: j['id'] as String? ?? '',
        name: j['name'] as String? ?? '',
        virtualIps: (j['virtualIps'] as List<dynamic>? ?? [])
            .map((e) => e as String)
            .toList(),
        version: j['version'] as String? ?? '',
        latencyMs: (j['latencyMs'] as num?)?.toInt(),
        online: j['online'] as bool? ?? false,
        endpoint: j['endpoint'] as String? ?? '',
        relay: j['relay'] as String? ?? '',
        role: j['role'] as String? ?? '',
        lastHandshake: j['lastHandshake'] as String? ?? '',
      );
}

/// Tool networks (ZT {id,name,status,type,dev,ips} / TS {id,name,status,online,ips}
/// have different key sets; modeled on the union, absent fields render as empty values).
class OverlayNetwork {
  final String id;
  final String name;
  final String status;
  final String type;
  final String dev;
  final bool? online;
  final List<String> ips;

  OverlayNetwork({
    required this.id,
    this.name = '',
    this.status = '',
    this.type = '',
    this.dev = '',
    this.online,
    required this.ips,
  });

  factory OverlayNetwork.fromJson(Map<String, dynamic> j) => OverlayNetwork(
        id: j['id'] as String? ?? '',
        name: j['name'] as String? ?? '',
        status: j['status'] as String? ?? '',
        type: j['type'] as String? ?? '',
        dev: j['dev'] as String? ?? '',
        online: j['online'] as bool?,
        ips: (j['ips'] as List<dynamic>? ?? [])
            .map((e) => e as String)
            .toList(),
      );
}

/// WireGuard interfaces (listenPort is a string column in the wg dump, parsed leniently).
class OverlayWGInterface {
  final String name;
  final String listenPort;
  final int peerCount;
  final List<OverlayPeer> peers;

  OverlayWGInterface({
    required this.name,
    this.listenPort = '',
    required this.peerCount,
    required this.peers,
  });

  factory OverlayWGInterface.fromJson(Map<String, dynamic> j) =>
      OverlayWGInterface(
        name: j['name'] as String? ?? '',
        listenPort: j['listenPort']?.toString() ?? '',
        peerCount: (j['peerCount'] as num?)?.toInt() ?? 0,
        peers: (j['peers'] as List<dynamic>? ?? [])
            .map((e) => OverlayPeer.fromJson(e as Map<String, dynamic>))
            .toList(),
      );
}

/// Per-tool observability snapshot (status ∈ ok | degraded | error | unavailable;
/// extra holds frp's tiered-observation process/tunnel counts; the web side likewise does not expand or render it).
class OverlayTool {
  final String tool;
  final String status;
  final String version;
  final String error;
  final List<OverlayNetwork> networks;
  final List<OverlayPeer> peers;
  final List<OverlayWGInterface> interfaces;
  final Map<String, dynamic>? extra;

  OverlayTool({
    required this.tool,
    required this.status,
    this.version = '',
    this.error = '',
    required this.networks,
    required this.peers,
    required this.interfaces,
    this.extra,
  });

  factory OverlayTool.fromJson(Map<String, dynamic> j) => OverlayTool(
        tool: j['tool'] as String? ?? '',
        status: j['status'] as String? ?? 'unavailable',
        version: j['version'] as String? ?? '',
        error: j['error'] as String? ?? '',
        networks: (j['networks'] as List<dynamic>? ?? [])
            .map((e) => OverlayNetwork.fromJson(e as Map<String, dynamic>))
            .toList(),
        peers: (j['peers'] as List<dynamic>? ?? [])
            .map((e) => OverlayPeer.fromJson(e as Map<String, dynamic>))
            .toList(),
        interfaces: (j['interfaces'] as List<dynamic>? ?? [])
            .map((e) => OverlayWGInterface.fromJson(e as Map<String, dynamic>))
            .toList(),
        extra: j['extra'] as Map<String, dynamic>?,
      );
}

/// overlay.status return.
class OverlayStatus {
  final List<OverlayTool> tools;

  OverlayStatus({required this.tools});

  factory OverlayStatus.fromJson(Map<String, dynamic> j) => OverlayStatus(
        tools: (j['tools'] as List<dynamic>? ?? [])
            .map((e) => OverlayTool.fromJson(e as Map<String, dynamic>))
            .toList(),
      );
}
