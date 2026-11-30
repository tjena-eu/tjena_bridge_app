import 'dart:convert';

import 'package:flutter/services.dart';

/// Thin wrapper around the Kotlin side (BridgeService, SecretStore, relay).
class Native {
  static const _ch = MethodChannel('eu.tjena.bridge/native');

  static Future<BridgeState> state() async => BridgeState(
    jsonDecode(await _ch.invokeMethod<String>('getState') ?? '{}'),
  );

  static Future<Map<String, dynamic>?> session() async {
    final s = await _ch.invokeMethod<String>('getSession');
    return s == null ? null : jsonDecode(s) as Map<String, dynamic>;
  }

  static Future<void> saveSetup({
    required Map<String, dynamic> bundle,
    required Map<String, dynamic> session,
    required String gateway,
  }) => _ch.invokeMethod('saveSetup', {
    'bundle': jsonEncode(bundle),
    'session': jsonEncode(session),
    'gateway': gateway,
  });

  static Future<void> updateBundle(Map<String, dynamic> bundle) =>
      _ch.invokeMethod('updateBundle', {'bundle': jsonEncode(bundle)});

  static Future<void> start() => _ch.invokeMethod('start');
  static Future<void> stop() => _ch.invokeMethod('stop');
  static Future<void> restart() => _ch.invokeMethod('restart');

  /// [path] for the bridge's provisioning API acting for [user] (a family
  /// member; empty = the owner).
  static String asUser(String path, String? user) => user == null || user.isEmpty
      ? path
      : '$path${path.contains('?') ? '&' : '?'}as_user=${Uri.encodeQueryComponent(user)}';

  /// Logs one user's WhatsApp accounts out of the bridge and unlinks their
  /// calls devices ('' = you; null = everyone). Best effort.
  static Future<void> logOutUser(String? user) async {
    // Calls devices first: after the logout the bridge no longer knows the
    // accounts, and they would count as the owner's.
    final phones = <String>[];
    try {
      final st = await wacall('GET', '/status', timeout: const Duration(seconds: 5));
      final owner = (await state()).owner;
      for (final a in (((st.json['whatsapp'] as Map?)?['accounts'] as List?) ?? []).cast<Map>()) {
        final u = a['user'] as String? ?? '';
        if (user == null || u == user || (user.isEmpty && (u.isEmpty || u == owner))) {
          phones.add(a['phone'] as String);
        }
      }
    } catch (_) {}
    for (final u in user == null ? (await state()).users : [user]) {
      try {
        final r = await relay('GET', asUser('/relay/provision/v3/whoami', u));
        for (final l in ((r.json['logins'] as List?) ?? []).cast<Map>()) {
          await relay('POST', asUser('/relay/provision/v3/logout/${Uri.encodeComponent('${l['id']}')}', u), body: {});
        }
      } catch (_) {}
    }
    for (final p in phones) {
      try {
        await wacall('POST', '/unlink', body: {'phone': p}, timeout: const Duration(seconds: 20));
      } catch (_) {}
    }
  }

  /// Calls the bridge's provisioning API through the local relay.
  static Future<RelayResponse> relay(
    String method,
    String path, {
    Object? body,
    Duration timeout = const Duration(seconds: 15),
  }) async {
    final raw = await _ch.invokeMethod<String>('relay', {
      'method': method,
      'path': path,
      'body': body == null ? null : jsonEncode(body),
      'timeoutMs': timeout.inMilliseconds,
    });
    final m = jsonDecode(raw ?? '{}') as Map<String, dynamic>;
    return RelayResponse(m['status'] as int? ?? 0, m['body'] as String? ?? '');
  }

  /// Calls the WhatsApp calls daemon's local API.
  static Future<RelayResponse> wacall(
    String method,
    String path, {
    Object? body,
    Duration timeout = const Duration(seconds: 15),
  }) async {
    final raw = await _ch.invokeMethod<String>('wacall', {
      'method': method,
      'path': path,
      'body': body == null ? null : jsonEncode(body),
      'timeoutMs': timeout.inMilliseconds,
    });
    final m = jsonDecode(raw ?? '{}') as Map<String, dynamic>;
    return RelayResponse(m['status'] as int? ?? 0, m['body'] as String? ?? '');
  }

  static Future<void> setCallsEnabled(bool on) =>
      _ch.invokeMethod('setCallsEnabled', {'on': on});

  static Future<void> setExtraUsers(List<String> users) =>
      _ch.invokeMethod('setExtraUsers', {'users': users});

  static Future<void> setGatewayUrl(String url) =>
      _ch.invokeMethod('setGatewayUrl', {'url': url});

  static Future<Map<String, dynamic>> options() async =>
      jsonDecode(await _ch.invokeMethod<String>('getOptions') ?? '{}')
          as Map<String, dynamic>;

  /// Saves bridge options and restarts the bridge if it runs.
  static Future<void> setOptions(Map<String, dynamic> options) =>
      _ch.invokeMethod('setOptions', {'options': jsonEncode(options)});

  /// Keys and trust as stored in the bridge's own database (read-only).
  static Future<Map<String, dynamic>> securityInfo() async =>
      jsonDecode(await _ch.invokeMethod<String>('securityInfo') ?? '{}')
          as Map<String, dynamic>;

  /// History import progress and problems (read-only).
  static Future<Map<String, dynamic>> historyInfo() async =>
      jsonDecode(await _ch.invokeMethod<String>('historyInfo') ?? '{}')
          as Map<String, dynamic>;

  /// Stops the bridge, marks chats whose history import stopped early, and
  /// starts it again so it copies the rest. Returns {chats, stored}.
  /// Fast history import: 'pause' / 'resume' double puppeting (restarts the
  /// bridge) or 'status' ({paused, import_done, pending, ...}).
  static Future<Map<String, dynamic>> doublePuppet(String action) async =>
      jsonDecode(
            await _ch.invokeMethod<String>('doublePuppet', {
                  'action': action,
                }) ??
                '{}',
          )
          as Map<String, dynamic>;

  /// Contact/chat names that differ from what the bridge's contact store says.
  static Future<Map<String, dynamic>> namesInfo() async =>
      jsonDecode(await _ch.invokeMethod<String>('namesInfo') ?? '{}')
          as Map<String, dynamic>;

  /// Applies the fixable names. Stops and restarts the bridge.
  static Future<Map<String, dynamic>> namesFix() async =>
      jsonDecode(await _ch.invokeMethod<String>('namesFix') ?? '{}')
          as Map<String, dynamic>;

  /// Copies stored history into tjena: [mode] "missing" (chats that stopped
  /// early), "held" (chats without a room yet) or "both"; [chats] (WhatsApp
  /// chat ids) overrides it; [login] limits it to one account. Restarts the bridge.
  static Future<Map<String, dynamic>> historyCatchup({
    String? mode,
    String? login,
    List<String>? chats,
  }) async =>
      jsonDecode(
            await _ch.invokeMethod<String>('historyCatchup', {
                  'mode': mode,
                  'login': login,
                  'chats': chats,
                }) ??
                '{}',
          )
          as Map<String, dynamic>;

  /// Stops creating and filling chats from history. Restarts the bridge.
  static Future<Map<String, dynamic>> historyStop() async =>
      jsonDecode(await _ch.invokeMethod<String>('historyStop') ?? '{}')
          as Map<String, dynamic>;

  static Future<void> setNotificationPrefs({
    required String style,
    required bool alerts,
  }) => _ch.invokeMethod('setNotificationPrefs', {
    'style': style,
    'alerts': alerts,
  });

  /// Opens Android's settings for one notification channel (or the whole app).
  static Future<void> openNotificationSettings([String? channel]) =>
      _ch.invokeMethod('openNotificationSettings', {'channel': channel});

  static Future<void> requestBatteryExemption() =>
      _ch.invokeMethod('requestBatteryExemption');

  static Future<String> recentLog() async =>
      await _ch.invokeMethod<String>('recentLog') ?? '';

  static Future<String> exportLogs() async =>
      await _ch.invokeMethod<String>('exportLogs') ?? '';

  static Future<bool> exportBackup(String passphrase) async =>
      await _ch.invokeMethod<bool>('exportBackup', {
        'passphrase': passphrase,
      }) ??
      false;

  static Future<bool> importBackup(String passphrase) async =>
      await _ch.invokeMethod<bool>('importBackup', {
        'passphrase': passphrase,
      }) ??
      false;

  static Future<void> wipe() => _ch.invokeMethod('wipe');

  // Moving to a new phone (screens/move_screen.dart).
  static Future<String> moveToken() async =>
      await _ch.invokeMethod<String>('moveToken') ?? '';

  /// Stops the bridge and writes the encrypted transfer file; returns its path.
  static Future<String> moveExport(String key) async =>
      await _ch.invokeMethod<String>('moveExport', {'key': key}) ?? '';

  static Future<String> moveInPath() async =>
      await _ch.invokeMethod<String>('moveInPath') ?? '';

  /// Replaces this phone's bridge with the received one (deletes the file).
  static Future<void> moveImport(String path, String key) =>
      _ch.invokeMethod('moveImport', {'path': path, 'key': key});

  static Future<void> moveCleanup() => _ch.invokeMethod('moveCleanup');

  // Moving without a camera: a key exchange, then both devices show a number.
  static Future<({String pub, String commit})> moveKexStart() async {
    final m = (await _ch.invokeMapMethod<String, String>('moveKexStart'))!;
    return (pub: m['pub']!, commit: m['commit']!);
  }

  static Future<({String key, String code})> moveKexDerive({
    required String peer,
    required bool oldSide,
    String? commit,
  }) async {
    final m = (await _ch.invokeMapMethod<String, String>(
        'moveKexDerive', {'peer': peer, 'oldSide': oldSide, 'commit': ?commit}))!;
    return (key: m['key']!, code: m['code']!);
  }

  static const proofHello = 'tjena-bridge move hello';
  static const proofImported = 'tjena-bridge move imported';

  static Future<String> moveProof(String key, String label) async =>
      await _ch.invokeMethod<String>('moveProof', {'key': key, 'label': label}) ?? '';

  static Future<bool> moveCheckProof(String key, String label, String? proof) async =>
      await _ch.invokeMethod<bool>('moveCheckProof', {'key': key, 'label': label, 'proof': proof}) ?? false;

  static Future<bool> hasCamera() async => await _ch.invokeMethod<bool>('hasCamera') ?? true;
}

class RelayResponse {
  final int status;
  final String body;
  RelayResponse(this.status, this.body);

  bool get ok => status >= 200 && status < 300;

  Map<String, dynamic> get json {
    try {
      final v = jsonDecode(body);
      return v is Map<String, dynamic> ? v : {'value': v};
    } catch (_) {
      return {'error': body};
    }
  }

  String get errorMessage {
    final j = json;
    return (j['error'] ?? j['errcode'] ?? 'Error $status').toString();
  }
}

class BridgeState {
  final Map<String, dynamic> raw;
  BridgeState(this.raw);

  bool get setUp => raw['set_up'] == true;
  bool get enabled => raw['enabled'] == true;
  bool get callsEnabled => raw['calls_enabled'] == true;
  String get serviceState => raw['service_state'] as String? ?? 'stopped';
  String? get serviceDetail => raw['service_detail'] as String?;
  String? get lastExit => raw['last_exit'] as String?;
  bool get batteryUnrestricted => raw['battery_unrestricted'] == true;
  bool get binariesPresent => raw['binaries_present'] == true;
  String get bridgeVersion => raw['bridge_version'] as String? ?? '?';
  String get appVersion => raw['app_version'] as String? ?? '?';
  String get owner => raw['owner'] as String? ?? '';
  String get slot => raw['slot'] as String? ?? '';
  String get botMxid => raw['bot_mxid'] as String? ?? '';
  String get gatewayUrl =>
      raw['gateway_url'] as String? ?? 'https://wap.tjena.eu';
  String? get homeserver => raw['homeserver'] as String?;
  List<String> get extraUsers =>
      (raw['extra_users'] as List?)?.cast<String>() ?? [];

  /// Everyone on the bridge: '' = the owner (you), then family members.
  List<String> get users => ['', ...extraUsers.where((u) => u.isNotEmpty && u != owner)];

  String userLabel(String user) => user.isEmpty ? 'You ($owner)' : user;
  String get notifStyle => raw['notif_style'] as String? ?? 'normal';
  bool get notifAlerts => raw['notif_alerts'] != false;

  Map<String, dynamic> get relay =>
      (raw['relay'] as Map?)?.cast<String, dynamic>() ?? {};
  bool get bridgeConnected => relay['bridge_connected'] == true;
  bool get upstreamConnected => relay['upstream_connected'] == true;
  bool get revoked => relay['revoked'] == true;
  String? get upstreamError => relay['upstream_error'] as String?;
  DateTime? get lastEvent =>
      DateTime.tryParse(relay['last_event'] as String? ?? '');

  /// Send pacing in the relay: rate_limit_hits, rate_limit_retried,
  /// rate_limit_handed_back, sends_waiting, last_rate_limit.
  Map<String, dynamic> get pace =>
      (relay['pace'] as Map?)?.cast<String, dynamic>() ?? {};
}
