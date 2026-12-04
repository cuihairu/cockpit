import 'dart:async';
import 'dart:convert';
import 'dart:io';

import 'package:flutter/material.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';
import 'package:web_socket_channel/io.dart';
import 'package:web_socket_channel/web_socket_channel.dart';
import 'package:xterm/xterm.dart';

import '../api/endpoints.dart';
import '../models/models.dart';
import '../state/settings.dart';

/// SSH terminal (M2/D7): POST tickets to exchange for a ticket → WS subprotocol handshake → xterm bidirectional forwarding.
/// Protocol aligned with the web TerminalModal: downstream {type:data|error|close}, upstream {type:input}.
class TerminalPage extends ConsumerStatefulWidget {
  const TerminalPage({super.key, required this.agent, required this.ssh});

  final Agent agent;
  final SshService ssh;

  @override
  ConsumerState<TerminalPage> createState() => _TerminalPageState();
}

enum _ConnState { connecting, connected, error }

class _TerminalPageState extends ConsumerState<TerminalPage> {
  final _terminal = Terminal(maxLines: 5000);
  WebSocketChannel? _channel;
  StreamSubscription<dynamic>? _sub;
  int _connectGeneration = 0;
  _ConnState _state = _ConnState.connecting;
  String _error = '';

  @override
  void initState() {
    super.initState();
    _connect();
  }

  Future<void> _connect() async {
    // On reconnect cancel the old subscription first: the old connection's onDone/onError no longer triggers _fail (W8).
    // The old channel is closed a little later, once the replacement connection is ready, so a close with an unfinished handshake does not block
    // establishing the new WebSocket.
    final generation = ++_connectGeneration;
    unawaited(_sub?.cancel());
    _sub = null;
    setState(() {
      _state = _ConnState.connecting;
      _error = '';
    });
    try {
      final api = await ref.read(apiProvider.future);
      final ticket = await api.createRemoteTicket(
        agentId: widget.agent.id,
        host: widget.ssh.host,
        port: widget.ssh.port,
      );
      final channel = await _openChannel(ticket.ticket);
      if (!mounted || generation != _connectGeneration) {
        await channel.sink.close();
        return;
      }
      setState(() => _state = _ConnState.connected);
      final oldChannel = _channel;
      _channel = channel;
      unawaited(oldChannel?.sink.close());
      _terminal.write('连接成功：${widget.ssh.host}:${widget.ssh.port}\r\n');
      _terminal.onOutput = (data) {
        channel.sink.add(jsonEncode({'type': 'input', 'data': data}));
      };
      // PTY size sync: xterm callback (cols, rows) → resize message → agent WindowChange
      _terminal.onResize = (width, height, pixelWidth, pixelHeight) {
        channel.sink.add(
          jsonEncode({'type': 'resize', 'rows': height, 'cols': width}),
        );
      };
      // Keep the subscription so dispose can cancel it: WS callbacks land in a true async zone,
      // and would still trigger _fail → setState(defunct) after tests/page destruction.
      _sub = channel.stream.listen(
        (msg) => _onServerMessage(msg as String, generation: generation),
        onError: (Object e) => _fail('连接错误：$e', generation: generation),
        onDone: () => _fail('连接已关闭', generation: generation),
      );
    } catch (e) {
      // Same-frame double-click race (W8 residual): a failed old-generation request must not wrongly close a connection the new generation already established.
      // An expired generation means this catch belongs to an old call superseded by a newer _connect; any
      // closing/clearing of _channel would break the new connection's send/receive, so just discard it.
      if (generation != _connectGeneration) return;
      // When a new connection fails the old channel is still alive (W8): close the zombie socket,
      // clear the xterm callbacks still pointing at the old channel, avoiding input going to an old stream nobody reads.
      unawaited(_channel?.sink.close());
      _channel = null;
      _terminal.onOutput = null;
      _terminal.onResize = null;
      _fail('$e', generation: generation);
    }
  }

  /// The ticket acts as the WS subprotocol; the self-signed toggle also applies to wss.
  Future<WebSocketChannel> _openChannel(String ticket) async {
    final server = Uri.parse(ref.read(settingsProvider).serverUrl);
    final wsScheme = server.scheme == 'https' ? 'wss' : 'ws';
    final uri = server.replace(scheme: wsScheme, path: '/api/remote/terminal');
    WebSocketChannel channel;
    if (server.scheme != 'https') {
      channel = IOWebSocketChannel.connect(uri, protocols: [ticket]);
    } else {
      final allowSelfSigned = ref.read(settingsProvider).allowSelfSigned;
      final client = HttpClient()
        ..badCertificateCallback = allowSelfSigned ? (_, _, _) => true : null;
      channel = IOWebSocketChannel.connect(
        uri,
        protocols: [ticket],
        customClient: client,
      );
    }
    // Connection-time exceptions are shown uniformly by the stream onError; ready carries the same-origin error but has no
    // consumer, so ignore it explicitly to avoid an unhandled async error on every handshake failure
    channel.ready.ignore();
    return channel;
  }

  void _onServerMessage(String raw, {int? generation}) {
    if (generation != null && generation != _connectGeneration) return;
    Object? parsed;
    try {
      parsed = jsonDecode(raw);
    } catch (_) {
      return;
    }
    if (parsed is! Map<String, dynamic>) return;
    switch (parsed['type']) {
      case 'data':
        _terminal.write(parsed['data'] as String? ?? '');
      case 'error':
        _terminal.write('\r\n错误: ${parsed['message']}\r\n');
      case 'close':
        _fail('连接已关闭', generation: generation);
    }
  }

  void _fail(String msg, {int? generation}) {
    if (generation != null && generation != _connectGeneration) return;
    if (!mounted) return;
    setState(() {
      // The fallback connection-closed literal (compared verbatim below) is suppressed in two cases:
      // a normal close while connected (keep an empty banner), or onError already wrote a specific
      // connection-error message — avoiding onDone overwriting a diagnosable message with a generic one
      final suppressClose =
          msg == '连接已关闭' &&
          (_state == _ConnState.connected || _error.isNotEmpty);
      if (!suppressClose) _error = msg;
      _state = _ConnState.error;
    });
  }

  @override
  void dispose() {
    _sub?.cancel();
    _channel?.sink.close();
    super.dispose();
  }

  @override
  Widget build(BuildContext context) {
    return Scaffold(
      appBar: AppBar(
        title: Text('终端 · ${widget.ssh.host}:${widget.ssh.port}'),
        actions: [
          if (_state != _ConnState.connecting)
            IconButton(
              icon: const Icon(Icons.refresh),
              tooltip: '重连',
              onPressed: _connect,
            ),
        ],
      ),
      body: Column(
        children: [
          if (_state == _ConnState.connecting) const LinearProgressIndicator(),
          if (_state == _ConnState.error)
            Padding(
              padding: const EdgeInsets.all(8),
              child: Row(
                children: [
                  const Icon(Icons.error_outline, color: Colors.red, size: 18),
                  const SizedBox(width: 6),
                  Expanded(
                    child: Text(
                      _error,
                      style: const TextStyle(color: Colors.red, fontSize: 12),
                    ),
                  ),
                ],
              ),
            ),
          Expanded(child: SafeArea(child: TerminalView(_terminal))),
        ],
      ),
    );
  }
}
