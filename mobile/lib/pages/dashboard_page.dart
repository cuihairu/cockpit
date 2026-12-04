import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import '../api/endpoints.dart';
import '../models/models.dart';
import '../state/settings.dart';

/// Dashboard: agent online/offline, unread alerts, and error alerts cards (M1 read-only).
class DashboardPage extends ConsumerStatefulWidget {
  const DashboardPage({super.key});

  @override
  ConsumerState<DashboardPage> createState() => _DashboardPageState();
}

class _DashboardPageState extends ConsumerState<DashboardPage> {
  // Future.wait is cached in a field: rebuilding build does not restart the load; reassigning it on pull-to-refresh triggers a refetch.
  Future<List<Object>>? _future;
  CockpitApi? _futureApi;

  Future<List<Object>> _load(CockpitApi api) =>
      Future.wait([api.agents(), api.alerts(), api.status()]);

  Future<void> _refresh(CockpitApi api) async {
    final f = _load(api);
    setState(() {
      _future = f;
      _futureApi = api;
    });
    try {
      await f;
    } catch (_) {
      // Errors are surfaced by the FutureBuilder; onRefresh itself does not rethrow.
    }
  }

  @override
  Widget build(BuildContext context) {
    final apiAsync = ref.watch(apiProvider);
    return apiAsync.when(
      loading: () => const Center(child: CircularProgressIndicator()),
      error: (e, _) => _ErrorRetry(message: e.toString()),
      data: (api) {
        if (_future == null || !identical(_futureApi, api)) {
          _future = _load(api);
          _futureApi = api;
        }
        final future = _future!;
        return RefreshIndicator(
          onRefresh: () => _refresh(api),
          child: FutureBuilder<List<Object>>(
            future: future,
            builder: (context, snap) {
              if (snap.connectionState != ConnectionState.done) {
                return const Center(child: CircularProgressIndicator());
              }
              if (snap.hasError) {
                return ListView(
                  children: [
                    const SizedBox(height: 80),
                    Center(child: Text('加载失败：${snap.error}')),
                  ],
                );
              }
              final agents = snap.data![0] as List;
              final alerts = snap.data![1] as List;
              final status = snap.data![2] as StatusSummary;
              final online = agents.where((a) => a.online).length;
              final unread = alerts.where((a) => !a.read).length;
              final errors = alerts
                  .where((a) => !a.read && a.type == 'error')
                  .length;
              return ListView(
                padding: const EdgeInsets.all(12),
                children: [
                  Row(
                    children: [
                      _Card(
                        label: '主机在线',
                        value: '$online',
                        sub: '/ ${agents.length}',
                        color: Theme.of(context).colorScheme.primary,
                      ),
                      const SizedBox(width: 12),
                      _Card(
                        label: '未读告警',
                        value: '$unread',
                        sub: unread > 0 ? '需关注' : '清爽',
                        color: unread > 0
                            ? Theme.of(context).colorScheme.tertiary
                            : Colors.green,
                      ),
                    ],
                  ),
                  const SizedBox(height: 12),
                  Row(
                    children: [
                      _Card(
                        label: '错误告警',
                        value: '$errors',
                        sub: errors > 0 ? '尽快处理' : '无',
                        color: errors > 0 ? Colors.red : Colors.green,
                      ),
                      const SizedBox(width: 12),
                      _Card(
                        label: '服务宕机',
                        value: '${status.servicesDown}',
                        sub: status.servicesDown > 0 ? '需关注' : '正常',
                        color: status.servicesDown > 0
                            ? Colors.red
                            : Colors.green,
                      ),
                    ],
                  ),
                  const SizedBox(height: 12),
                  Row(
                    children: [
                      _Card(
                        label: '域名临期',
                        value: '${status.domainsExpiring}',
                        sub: '/ ${status.domainsValid} 正常',
                        color: status.domainsExpiring > 0
                            ? Colors.orange
                            : Colors.green,
                      ),
                      const SizedBox(width: 12),
                      _Card(
                        label: '证书临期',
                        value: '${status.certsExpiring}',
                        sub: '/ ${status.certsValid} 正常',
                        color: status.certsExpiring > 0
                            ? Colors.orange
                            : Colors.green,
                      ),
                    ],
                  ),
                ],
              );
            },
          ),
        );
      },
    );
  }
}

class _Card extends StatelessWidget {
  const _Card({
    required this.label,
    required this.value,
    required this.sub,
    required this.color,
  });

  final String label;
  final String value;
  final String sub;
  final Color color;

  @override
  Widget build(BuildContext context) {
    return Expanded(
      child: Card(
        child: Padding(
          padding: const EdgeInsets.all(16),
          child: Column(
            crossAxisAlignment: CrossAxisAlignment.start,
            children: [
              Text(label, style: Theme.of(context).textTheme.labelMedium),
              const SizedBox(height: 6),
              Row(
                crossAxisAlignment: CrossAxisAlignment.baseline,
                textBaseline: TextBaseline.alphabetic,
                children: [
                  Text(
                    value,
                    style: Theme.of(context).textTheme.headlineLarge
                        ?.apply(color: color),
                  ),
                  const SizedBox(width: 4),
                  Text(sub, style: Theme.of(context).textTheme.bodySmall),
                ],
              ),
            ],
          ),
        ),
      ),
    );
  }
}

class _ErrorRetry extends ConsumerWidget {
  const _ErrorRetry({required this.message});

  final String message;

  @override
  Widget build(BuildContext context, WidgetRef ref) {
    return Center(
      child: Column(
        mainAxisSize: MainAxisSize.min,
        children: [
          Text(message, textAlign: TextAlign.center),
          const SizedBox(height: 8),
          OutlinedButton(
            onPressed: () => ref.invalidate(apiProvider),
            child: const Text('重试'),
          ),
        ],
      ),
    );
  }
}
