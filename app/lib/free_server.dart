import 'package:detour_vpn/detour_vpn.dart';
import 'package:flutter/material.dart';

import 'theme.dart';

const freeServerDetail = 'Free, through Cloudflare WARP';

/// Asks the user to accept Cloudflare's terms, then adds a free server.
/// Returns its name, or null if cancelled or it failed.
Future<String?> addFreeServer(BuildContext context, VpnRepository vpn, Set<String> existingNames) async {
  final agreed = await showDialog<bool>(
    context: context,
    builder: (context) => const _TermsDialog(),
  );
  if (agreed != true || !context.mounted) return null;

  var name = 'Free';
  for (var i = 2; existingNames.contains(name); i++) {
    name = 'Free $i';
  }
  showDialog<void>(
    context: context,
    barrierDismissible: false,
    builder: (_) => const PopScope(
      canPop: false,
      child: AlertDialog(
        content: Row(
          children: [
            CircularProgressIndicator(),
            SizedBox(width: 24),
            Expanded(child: Text('Setting up your free server…')),
          ],
        ),
      ),
    ),
  );
  String? error;
  try {
    await vpn.addWarp(name);
  } on VpnRepositoryException catch (e) {
    error = e.message;
  }
  if (!context.mounted) return null;
  Navigator.pop(context);
  if (error != null) {
    showMessage(context, error);
    return null;
  }
  return name;
}

class _TermsDialog extends StatelessWidget {
  const _TermsDialog();

  @override
  Widget build(BuildContext context) {
    final theme = Theme.of(context);
    return AlertDialog(
      scrollable: true,
      title: const Text('Use a free server?'),
      content: Column(
        crossAxisAlignment: CrossAxisAlignment.start,
        children: [
          const Text(
            "This connects through Cloudflare's free WARP service, so you don't need a server of your own.\n\n"
            "It's experimental. Sites usually still see your country. Cloudflare carries your traffic, "
            'like any VPN provider would. Detour is not made by or affiliated with Cloudflare.\n\n'
            "By continuing you agree to Cloudflare's terms and privacy policy:",
          ),
          const SizedBox(height: 8),
          SelectableText(
            'cloudflare.com/application/terms\ncloudflare.com/application/privacypolicy',
            style: theme.textTheme.bodyMedium?.copyWith(color: theme.colorScheme.primary),
          ),
        ],
      ),
      actions: [
        TextButton(onPressed: () => Navigator.pop(context, false), child: const Text('Cancel')),
        FilledButton(onPressed: () => Navigator.pop(context, true), child: const Text('Agree and add')),
      ],
    );
  }
}
