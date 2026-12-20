// Cloudly admin: the gofilament-saas live demo. One web build serves all five
// panels (/platform, /app, /agent, /reseller, /distributor); the panel is the
// first segment of the URL, and each panel shows its own demo seats.
import 'dart:async';
import 'dart:convert';

// ignore: deprecated_member_use
import 'package:flutter/material.dart';
import 'package:gofilament_admin/gofilament_admin.dart';
import 'package:http/http.dart' as http;

void main() => runApp(DemoApp(seats: seatsFor(_panelFromUri(Uri.base))));

String _panelFromUri(Uri uri) =>
    uri.pathSegments.isEmpty ? '' : uri.pathSegments.first;

DemoLogin _seat(String email, String name) => DemoLogin(
    email: email,
    password: 'demo',
    label: 'Sign in as $name',
    debugOnly: false,
    submit: true);

/// The demo seats of one panel (the same six as demo/seats.go).
List<DemoLogin> seatsFor(String panel) {
  switch (panel) {
    case 'platform':
      return [_seat('admin@cloudly.test', 'Priya Platform')];
    case 'app':
      return [
        _seat('owner@northwind.test', 'Omar Owner'),
        _seat('owner@bluebird.test', 'Chloe Client'),
      ];
    case 'agent':
      return [_seat('ari@agents.test', 'Ari Agent')];
    case 'reseller':
      return [_seat('rae@stackshop.test', 'Rae Reseller')];
    case 'distributor':
      return [_seat('dan@widewave.test', 'Dan Distributor')];
    default:
      return const [];
  }
}

class DemoApp extends StatelessWidget {
  const DemoApp({super.key, required this.seats});

  final List<DemoLogin> seats;

  @override
  Widget build(BuildContext context) {
    return Directionality(
      textDirection: TextDirection.ltr,
      child: Column(children: [
        Expanded(child: GoFilamentAdmin(demoLogins: seats)),
        const ResetStrip(),
      ]),
    );
  }
}

/// A one-line strip under the app: this is a shared demo whose data resets.
class ResetStrip extends StatefulWidget {
  const ResetStrip({super.key});

  @override
  State<ResetStrip> createState() => _ResetStripState();
}

class _ResetStripState extends State<ResetStrip> {
  int? _minutes;
  Timer? _timer;

  @override
  void initState() {
    super.initState();
    _load();
    _timer = Timer.periodic(const Duration(minutes: 1), (_) => _load());
  }

  @override
  void dispose() {
    _timer?.cancel();
    super.dispose();
  }

  Future<void> _load() async {
    try {
      final res = await http.get(Uri.base.resolve('/demo/status'));
      final m = jsonDecode(res.body) as Map<String, dynamic>;
      if (mounted) setState(() => _minutes = m['next_reset_minutes'] as int?);
    } catch (_) {
      // the strip still shows without the countdown
    }
  }

  @override
  Widget build(BuildContext context) {
    final when = _minutes == null ? '' : ' (next reset in $_minutes min)';
    return Container(
      key: const Key('demo-reset-strip'),
      width: double.infinity,
      color: const Color(0xFF1E3A8A),
      padding: const EdgeInsets.symmetric(horizontal: 12, vertical: 6),
      child: Text(
        'Live demo: changes are shared and the sample data resets every hour$when',
        textAlign: TextAlign.center,
        style: const TextStyle(
            color: Color(0xFFEFF6FF),
            fontSize: 12.5,
            decoration: TextDecoration.none),
      ),
    );
  }
}
