import 'package:flutter/material.dart';
import 'package:flutter/services.dart';
import 'package:flutter_riverpod/flutter_riverpod.dart';

import 'pages/home_page.dart';
import 'pages/login_page.dart';
import 'pages/server_setup_page.dart';
import 'state/auth.dart';
import 'state/settings.dart';
import 'theme/app_theme.dart';
import 'widgets/lock_gate.dart';

void main() {
  WidgetsFlutterBinding.ensureInitialized();
  // Fallback styling for the status bar / navigation bar: the concrete light/dark
  // values are overridden per theme by MaterialApp.theme's appBarTheme / NavigationBar (see the ThemeData below).
  SystemChrome.setSystemUIOverlayStyle(const SystemUiOverlayStyle(
    statusBarColor: Colors.transparent,
    statusBarIconBrightness: Brightness.dark,
    statusBarBrightness: Brightness.light,
    systemNavigationBarColor: Color(0xFFFFFFFF),
    systemNavigationBarIconBrightness: Brightness.dark,
  ));
  runApp(const ProviderScope(child: CockpitApp()));
}

class CockpitApp extends ConsumerStatefulWidget {
  const CockpitApp({super.key});

  @override
  ConsumerState<CockpitApp> createState() => _CockpitAppState();
}

class _CockpitAppState extends ConsumerState<CockpitApp> {
  @override
  void initState() {
    super.initState();
    // Restore the login state after settings finishes loading from disk.
    ref.listenManual(settingsProvider, (prev, next) {
      if (next.loaded && (prev == null || !prev.loaded)) {
        ref.read(authProvider.notifier).bootstrap();
      }
    });
  }

  @override
  Widget build(BuildContext context) {
    final settings = ref.watch(settingsProvider);
    final api = ref.watch(apiProvider);
    final auth = ref.watch(authProvider);

    Widget page;
    if (!settings.loaded) {
      page = const Scaffold(
          body: Center(child: CircularProgressIndicator()));
    } else if (!settings.configured) {
      page = const ServerSetupPage();
    } else {
      page = api.when(
        loading: () => const Scaffold(
            body: Center(child: CircularProgressIndicator())),
        error: (e, _) => const ServerSetupPage(),
        data: (_) => switch (auth) {
          AuthTotpRequired() => const LoginPage(),
          Authenticated() =>
            // The biometric lock only guards the already-logged-in view; the login flow itself already requires authentication
            settings.biometricLock
                ? const LockGate(child: HomePage())
                : const HomePage(),
          _ => const LoginPage(),
        },
      );
    }

    final skin = resolveAppSkin(settings.themeSkin);
    return MaterialApp(
      title: 'Cockpit',
      // Theme skin + light/dark mode are configurable (Settings page -> Theme appearance); the palette convention matches the Web side
      theme: buildAppTheme(skin, Brightness.light),
      darkTheme: buildAppTheme(skin, Brightness.dark),
      themeMode: themeModeOf(settings.themeMode),
      home: page,
    );
  }
}
