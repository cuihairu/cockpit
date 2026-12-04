import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../api/endpoints.dart';
import '../models/models.dart';
import '../state/settings.dart';

/// Overlay network observability page (M3 roadmap): per-agent read-only snapshot — tool cards (status/version/
/// networks/peers/WireGuard interfaces) + the local virtual-network identity from capability metadata.
/// Write actions such as join/leave and daemon start/stop stay on the desktop — "mobile views, desktop edits".
class OverlayPage extends ConsumerStatefulWidget {
  const OverlayPage({super.key, required this.agent});

  final Agent agent;

  @override
  ConsumerState<OverlayPage> createState() => _OverlayPageState();
}

class _OverlayPageState extends ConsumerState<OverlayPage> {
  late Future<OverlayStatus> _future;

  @override
  void initState() {
    super.initState();
    _reload();
  }

  void _reload() {
    _future = ref
        .read(apiProvider.future)
        .then((api) => api.overlayStatus(widget.agent.id));
  }

  // Aligned with the web Network page TOOL_LABELS / STATUS_LABELS / STATUS_COLORS
  static const _toolLabel = <String, String>{
    'zerotier': 'ZeroTier',
    'tailscale': 'Tailscale',
    'wireguard': 'WireGuard',
    'frp': 'frp',
  };

  static const _statusMeta = <String, (String, Color)>{
    'ok': ('正常', Colors.green),
    'degraded': ('降级', Colors.orange),
    'error': ('错误', Colors.red),
    'unavailable': ('未安装', Colors.grey),
  };

  String _peerName(OverlayPeer p) => p.name.isNotEmpty ? p.name : p.id;

  /// capability metadata.identity (reported by detector extractIdentity):
  /// ZT {nodeId, networks[]} / TS {id, hostName} — missing fields are skipped.
  List<String> _identityChips() {
    Map<String, dynamic>? identity;
    for (final c in widget.agent.capabilities) {
      if (c.type == 'overlay') {
        identity = c.metadata?['identity'] as Map<String, dynamic>?;
        break;
      }
    }
    if (identity == null) return const [];
    final chips = <String>[];
    final zt = identity['zerotier'] as Map<String, dynamic>?;
    final nodeId = zt?['nodeId'] as String?;
    if (nodeId != null && nodeId.isNotEmpty) {
      final nets = (zt?['networks'] as List<dynamic>? ?? []).length;
      chips.add('ZeroTier $nodeId${nets > 0 ? '（$nets 个网络）' : ''}');
    }
    final ts = identity['tailscale'] as Map<String, dynamic>?;
    final tsName = (ts?['hostName'] as String?) ?? (ts?['id'] as String?);
    if (tsName != null && tsName.isNotEmpty) chips.add('Tailscale $tsName');
    return chips;
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(title: Text('组网观测 · ${widget.agent.hostname}')),
      body: RefreshIndicator(
        onRefresh: () async => setState(_reload),
        child: FutureBuilder<OverlayStatus>(
          future: _future,
          builder: (context, snap) {
            if (snap.connectionState != ConnectionState.done) {
              return const Center(child: CircularProgressIndicator());
            }
            if (snap.hasError) {
              return ListView(children: [
                const SizedBox(height: 80),
                Center(child: Text('加载失败：${snap.error}')),
              ]);
            }
            final tools = snap.data!.tools
                .where((t) => t.status != 'unavailable')
                .toList();
            final identity = _identityChips();
            if (tools.isEmpty) {
              return ListView(children: [
                if (identity.isNotEmpty) ..._identityCard(identity),
                const SizedBox(height: 80),
                const Center(child: Text('未检测到组网工具')),
              ]);
            }
            return ListView(children: [
              if (identity.isNotEmpty) ..._identityCard(identity),
              for (final t in tools) _toolCard(t),
              const SizedBox(height: 16),
            ]);
          },
        ),
      ),
    );
  }

  List<Widget> _identityCard(List<String> chips) {
    return [
      Padding(
        padding: const EdgeInsets.fromLTRB(16, 12, 16, 0),
        child: Wrap(
          spacing: 8,
          runSpacing: 4,
          children: [
            for (final c in chips)
              Chip(
                label: Text(c),
                visualDensity: VisualDensity.compact,
                backgroundColor: Theme.of(context)
                    .colorScheme
                    .surfaceContainerHighest,
              ),
          ],
        ),
      ),
    ];
  }

  Widget _toolCard(OverlayTool t) {
    final meta = _statusMeta[t.status] ?? _statusMeta['unavailable']!;
    final label = _toolLabel[t.tool] ?? t.tool;
    return Card(
      margin: const EdgeInsets.fromLTRB(12, 12, 12, 0),
      child: Padding(
        padding: const EdgeInsets.symmetric(vertical: 8),
        child: Column(
          crossAxisAlignment: CrossAxisAlignment.start,
          mainAxisSize: MainAxisSize.min,
          children: [
            ListTile(
              dense: true,
              title: Text(
                  '$label${t.version.isNotEmpty ? ' · v${t.version}' : ''}',
                  style: const TextStyle(fontWeight: FontWeight.w600)),
              trailing: Text(meta.$1,
                  style: TextStyle(
                      color: meta.$2, fontWeight: FontWeight.w600)),
            ),
            if (t.error.isNotEmpty)
              Padding(
                padding: const EdgeInsets.symmetric(horizontal: 16),
                child: Text(t.error,
                    style: TextStyle(
                        fontSize: 12,
                        color: Theme.of(context).colorScheme.error)),
              ),
            if (t.tool == 'frp') _frpProcesses(t),
            for (final n in t.networks)
              ListTile(
                dense: true,
                leading: const Icon(Icons.lan),
                title: Text(n.name.isNotEmpty ? '${n.name}（${n.id}）' : n.id),
                subtitle: Text(
                    '${n.status.isEmpty ? (n.online == true ? '在线' : '离线') : n.status}'
                    '${n.ips.isNotEmpty ? ' · ${n.ips.join('、')}' : ''}'),
              ),
            for (final i in t.interfaces)
              ListTile(
                dense: true,
                leading: const Icon(Icons.cable),
                title: Text(i.name),
                subtitle: Text(
                    '${i.peerCount} 个 peer${i.listenPort.isNotEmpty ? ' · 监听 ${i.listenPort}' : ''}'),
              ),
            for (final p in t.peers)
              ListTile(
                dense: true,
                leading: Icon(
                  p.online ? Icons.check_circle : Icons.cancel,
                  color: p.online ? Colors.green : Colors.grey,
                  size: 20,
                ),
                title: Text(_peerName(p)),
                subtitle: Text(
                    '${p.virtualIps.isNotEmpty ? p.virtualIps.join('、') : (p.endpoint.isNotEmpty ? p.endpoint : '—')}'
                    '${p.latencyMs != null ? ' · ${p.latencyMs}ms' : ''}'
                    '${p.relay.isNotEmpty ? ' · 中继 ${p.relay}' : ''}'),
              ),
          ],
        ),
      ),
    );
  }

  /// frp tiered observability: extra.frpc/frps process state (the web side has not expanded this either, so mobile shows one
  /// read-only line; tunnel counts require admin API config, presentation stays on the desktop).
  Widget _frpProcesses(OverlayTool t) {
    bool? runningOf(String key) {
      final m = t.extra?[key] as Map<String, dynamic>?;
      return m?['running'] as bool?;
    }

    final frpc = runningOf('frpc');
    final frps = runningOf('frps');
    if (frpc == null && frps == null) return const SizedBox.shrink();
    String flag(bool? v) => v == true ? '运行中' : '未运行';
    return Padding(
      padding: const EdgeInsets.symmetric(horizontal: 16),
      child: Text(
          'frpc ${flag(frpc)} · frps ${flag(frps)}',
          style: TextStyle(
              fontSize: 12,
              color: Theme.of(context).colorScheme.onSurfaceVariant)),
    );
  }
}
