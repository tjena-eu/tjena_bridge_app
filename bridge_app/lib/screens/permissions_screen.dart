import 'package:flutter/material.dart';

import '../native.dart';
import 'widgets.dart';

/// Screen 4: who may use this bridge. The owner is the admin; family members
/// chat and call only with their own WhatsApp accounts.
class PermissionsScreen extends StatefulWidget {
  final BridgeState state;
  final Future<void> Function() refresh;
  const PermissionsScreen({
    required this.state,
    required this.refresh,
    super.key,
  });
  @override
  State<PermissionsScreen> createState() => _PermissionsScreenState();
}

class _PermissionsScreenState extends State<PermissionsScreen> {
  final _ctrl = TextEditingController();
  String? _error;
  bool _saving = false;
  // user ('' = owner) -> their WhatsApp accounts (names or numbers); null = loading/unknown
  Map<String, List<String>>? _accounts;
  // phone digits -> calls device online
  Map<String, bool> _calls = {};

  static final _mxid = RegExp(r'^@[a-z0-9._=/+-]+:[a-zA-Z0-9.-]+(:\d+)?$');

  @override
  void initState() {
    super.initState();
    _loadAccounts();
  }

  @override
  void didUpdateWidget(covariant PermissionsScreen old) {
    super.didUpdateWidget(old);
    if (old.state.extraUsers.join(',') != widget.state.extraUsers.join(',')) {
      _loadAccounts();
    }
  }

  Future<void> _loadAccounts() async {
    if (!widget.state.bridgeConnected) return;
    final out = <String, List<String>>{};
    for (final u in widget.state.users) {
      try {
        final r = await Native.relay(
          'GET',
          Native.asUser('/relay/provision/v3/whoami', u),
        );
        if (!r.ok) continue;
        out[u] = [
          for (final l in ((r.json['logins'] as List?) ?? []).cast<Map>())
            ((l['profile'] as Map?)?['phone'] ??
                    (l['profile'] as Map?)?['name'] ??
                    l['id'])
                .toString(),
        ];
      } catch (_) {}
    }
    final calls = <String, bool>{};
    try {
      final st = await Native.wacall(
        'GET',
        '/status',
        timeout: const Duration(seconds: 4),
      );
      for (final a
          in (((st.json['whatsapp'] as Map?)?['accounts'] as List?) ?? [])
              .cast<Map>()) {
        calls[a['phone'] as String] = a['connected'] == true;
      }
    } catch (_) {}
    if (mounted) {
      setState(() {
        _accounts = out;
        _calls = calls;
      });
    }
  }

  Future<void> _save(List<String> users) async {
    setState(() {
      _saving = true;
      _error = null;
    });
    try {
      await Native.setExtraUsers(users);
      await widget.refresh();
      if (mounted) toast(context, 'Saved. The bridge restarts.');
    } catch (e) {
      setState(() => _error = e.toString());
    } finally {
      if (mounted) setState(() => _saving = false);
    }
  }

  Future<void> _add() async {
    final u = _ctrl.text.trim();
    if (!_mxid.hasMatch(u)) {
      setState(
        () => _error =
            'Enter a full Matrix ID like @friend:tjena.eu. Wildcards and whole domains are not allowed.',
      );
      return;
    }
    final server = widget.state.owner.split(':').skip(1).join(':');
    if (u.split(':').skip(1).join(':') != server) {
      setState(
        () => _error =
            'Only users of $server can use your bridge (it runs on that server).',
      );
      return;
    }
    if (u == widget.state.owner || widget.state.extraUsers.contains(u)) {
      setState(() => _error = 'Already listed.');
      return;
    }
    final ok = await confirm(
      context,
      'Add $u to your bridge?',
      'They can link their own WhatsApp account to this bridge (or you do it for them on the WhatsApp tab) and '
          'chat and call with it from their tjena. Other members can\'t see their account.\n\n'
          'Their WhatsApp messages are decrypted on THIS phone, and you as the admin can see their accounts '
          'and pairing codes here. Only do this for people who trust you, like your family.',
      ok: 'Add',
      danger: true,
    );
    if (!ok) return;
    _ctrl.clear();
    await _save([...widget.state.extraUsers, u]);
  }

  Future<void> _remove(String u) async {
    final accounts = _accounts?[u] ?? const [];
    final ok = await confirm(
      context,
      'Remove $u?',
      accounts.isEmpty
          ? 'They can no longer use this bridge.'
          : 'Their WhatsApp ${accounts.length == 1 ? 'account' : 'accounts'} (${accounts.join(', ')}) and calls '
                'devices are logged out of this bridge, and they can no longer use it. Depending on your setting '
                '(Settings → Chats & history), their bridged chats are removed from their tjena.',
      ok: 'Remove',
      danger: true,
    );
    if (!ok) return;
    setState(() => _saving = true);
    await Native.logOutUser(u);
    await _save(widget.state.extraUsers.where((x) => x != u).toList());
  }

  Widget _userCard(String user) {
    final s = widget.state;
    final accounts = _accounts?[user];
    final t = Theme.of(context);
    String detail;
    if (!s.bridgeConnected) {
      detail = 'WhatsApp accounts: shown when the bridge runs';
    } else if (accounts == null) {
      detail = 'Loading WhatsApp accounts…';
    } else if (accounts.isEmpty) {
      detail = user.isEmpty
          ? 'No WhatsApp account linked'
          : 'No WhatsApp account yet — link one on the WhatsApp tab ("Link for")';
    } else {
      detail = accounts
          .map((a) {
            final c = _calls[a.replaceAll(RegExp(r'[^0-9]'), '')];
            return '$a${c == null
                ? ''
                : c
                ? ' · calls on'
                : ' · calls connecting'}';
          })
          .join('\n');
    }
    return Card(
      child: ListTile(
        leading: Icon(
          user.isEmpty ? Icons.verified_user : Icons.person_outline,
        ),
        title: Text(user.isEmpty ? s.owner : user),
        subtitle: Text(
          '${user.isEmpty ? 'Owner · admin' : 'Family member'}\n$detail',
          style: t.textTheme.bodySmall,
        ),
        isThreeLine: true,
        trailing: user.isEmpty
            ? null
            : IconButton(
                tooltip: 'Remove',
                icon: const Icon(Icons.delete_outline),
                onPressed: _saving ? null : () => _remove(user),
              ),
      ),
    );
  }

  @override
  Widget build(BuildContext context) {
    final s = widget.state;
    return RefreshIndicator(
      onRefresh: _loadAccounts,
      child: ListView(
        padding: const EdgeInsets.all(16),
        children: [
          Text(
            'Who can use this bridge',
            style: Theme.of(context).textTheme.headlineSmall,
          ),
          const SizedBox(height: 12),
          for (final u in s.users) _userCard(u),
          const SizedBox(height: 16),
          const WarningCard(
            title: 'For family only',
            text:
                'Every member\'s WhatsApp messages pass through this phone, and you as the admin can see their '
                'accounts. Members only see and call with their own accounts. One thing is shared: if two '
                'members have the same contact, its name in tjena comes from one of them. '
                'People not listed here can\'t use the bridge at all.',
          ),
          const SizedBox(height: 12),
          TextField(
            controller: _ctrl,
            decoration: InputDecoration(
              labelText: 'Add family member (full Matrix ID)',
              hintText:
                  '@anna:${s.owner.contains(':') ? s.owner.split(':').skip(1).join(':') : 'tjena.eu'}',
              helperText: 'Only users of your bridge\'s server',
            ),
          ),
          const SizedBox(height: 8),
          FilledButton.tonal(
            onPressed: _saving ? null : _add,
            child: const Text('Add member'),
          ),
          if (_saving)
            const Padding(
              padding: EdgeInsets.only(top: 12),
              child: LinearProgressIndicator(),
            ),
          if (_error != null)
            Padding(
              padding: const EdgeInsets.only(top: 12),
              child: ErrorText(_error!),
            ),
        ],
      ),
    );
  }
}
