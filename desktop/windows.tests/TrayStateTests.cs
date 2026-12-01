using Cage.Windows;

// The tray's state: what the page says counts only while the window shows it.
internal static class TrayStateTests
{
    internal static void Run()
    {
        var assertions = 0;
        void Check(bool condition, string message) { assertions++; if (!condition) throw new Exception("tray state: " + message); }
        static TrayReport Says(string environment, bool workbench = true, string status = "状态", string network = "") =>
            TrayReport.Parse(environment, status, network, workbench);
        static TrayState Shown(TrayReport report)
        {
            var state = new TrayState();
            state.ShowConnecting(); state.PageLeaves(); state.PageSays(report); state.ShowPage();
            return state;
        }
        void Nothing(TrayState state, string icon, string when)
        {
            Check(state.Environment == TrayEnvironment.Unknown, "an old environment state " + when);
            Check(state.EnvironmentCommand == null && !state.Workbench, "commands offered " + when);
            Check(state.Status("未连接") == "未连接", "an old state named " + when);
            Check(state.Icon(false) == icon, $"icon {state.Icon(false)} {when}");
        }

        Nothing(new TrayState(), "running", "before anything is shown");

        // Each environment state: its icon and the command offered.
        foreach (var (name, environment, icon, command) in new (string, TrayEnvironment, string, string?)[] {
            ("running", TrayEnvironment.Running, "running", "stopEnvironment"),
            ("stopped", TrayEnvironment.Stopped, "stopped", "startEnvironment"),
            ("starting", TrayEnvironment.Starting, "busy", null),
            ("stopping", TrayEnvironment.Stopping, "busy", null),
            ("busy", TrayEnvironment.Busy, "busy", null),
            ("error", TrayEnvironment.Error, "error", null),
            ("unknown", TrayEnvironment.Unknown, "running", null),
            ("other", TrayEnvironment.Unknown, "running", null),
        })
        {
            var state = Shown(Says(name));
            Check(state.Environment == environment && state.Icon(false) == icon && state.EnvironmentCommand == command, "the state of " + name);
            Check(state.Icon(true) == (icon is "error" or "busy" ? icon : "update"), "a newer release with " + name);
            Check(Shown(Says(name, workbench: false)).EnvironmentCommand == null, "a command for a page without the workbench: " + name);
        }
        Check(Shown(Says("running", status: "运行中", network: "外网已放行")).Status("未连接") == "运行中 · 外网已放行", "network after the state");
        Check(Shown(Says("running", status: "运行中")).Status("未连接") == "运行中", "state without the network");
        Check(Shown(Says("unknown", workbench: false, status: "已锁定")).Status("未连接") == "已锁定", "the lock screen's own state");
        Check(Shown(TrayReport.None).Status("未连接") == "", "a page that says nothing was named 未连接");
        Check(Shown(Says("running", status: new string('长', 200))).Status("").Length == 80, "long state not cut");

        // A page can report before its load finishes, and again once shown.
        var early = new TrayState();
        early.ShowConnecting(); early.PageLeaves(); early.PageSays(Says("running"));
        Nothing(early, "running", "from a page not shown yet");
        early.ShowPage();
        Check(early.EnvironmentCommand == "stopEnvironment", "a report made while loading was lost");

        // Navigating or reloading by itself, the page takes its state along.
        var moved = Shown(Says("running"));
        moved.PageLeaves();
        Check(moved.Environment == TrayEnvironment.Unknown && !moved.Workbench && moved.Status("未连接") == "", "state kept after the page left");
        moved.PageSays(Says("stopped"));
        Check(moved.EnvironmentCommand == "startEnvironment", "the new page's state");

        // Reconnecting, reloading the interface and a pending update.
        foreach (var show in new Action<TrayState>[] { state => state.ShowConnecting(), state => state.ShowChoice() })
        {
            var state = Shown(Says("running"));
            show(state);
            Nothing(state, "running", "under the window's own screen");
            state.PageSays(Says("running"));
            Nothing(state, "running", "from a page under the window's own screen");
        }

        // The error screen: a page that recovers under it neither clears the
        // mark nor offers 停止环境, whose confirmation nobody could see.
        var failed = Shown(Says("running"));
        failed.ShowError();
        Nothing(failed, "error", "on the error screen");
        failed.PageSays(Says("running"));
        Nothing(failed, "error", "from a page under the error screen");
        failed.ShowConnecting();
        Nothing(failed, "error", "while trying again");
        failed.ShowError();
        Nothing(failed, "error", "after failing again");
        failed.ShowConnecting(); failed.PageLeaves();
        // Opened, with a page that has no environment state (locked).
        failed.PageSays(Says("unknown", workbench: false, status: "已锁定"));
        failed.ShowPage();
        Check(failed.Icon(false) == "running" && failed.Status("未连接") == "已锁定", "the error mark stayed after the page opened");
        failed.ShowError(); failed.ShowChoice();
        Nothing(failed, "running", "with a pending update after an error");

        // A page's own error is over when it says something else.
        var lost = Shown(Says("error", status: "连接中断"));
        Check(lost.Icon(true) == "error" && lost.Status("未连接") == "连接中断" && lost.EnvironmentCommand == null && lost.Workbench, "a lost connection");
        lost.PageSays(Says("running"));
        Check(lost.Icon(false) == "running" && lost.EnvironmentCommand == "stopEnvironment", "the error mark stayed after reconnecting");

        // The menu is open while the state changes: its item does what it says
        // or nothing, and never the opposite.
        var menu = Shown(Says("running"));
        var offered = menu.EnvironmentCommand;
        Check(menu.StillOffered(offered) == "stopEnvironment", "停止环境 did nothing");
        foreach (var next in new[] { "stopped", "starting", "stopping", "busy", "error", "unknown" })
        {
            menu.PageSays(Says(next));
            Check(menu.StillOffered(offered) == null, "停止环境 acted once the environment was " + next);
        }
        menu.PageSays(Says("running"));
        menu.ShowError();
        Check(menu.StillOffered(offered) == null, "停止环境 acted on a page under the error screen");
        Check(menu.StillOffered(null) == null, "a disabled item acted");
        menu = Shown(Says("stopped"));
        offered = menu.EnvironmentCommand;
        menu.PageSays(Says("running"));
        Check(menu.StillOffered(offered) == null, "启动环境 stopped the environment");

        // The update row: in 设置 → 关于 with the workbench, else the release
        // page, also with a newer version named on the row.
        Check(Shown(Says("running")).Update(false) == TrayUpdate.Check, "检查更新 with the workbench");
        Check(Shown(Says("running")).Update(true) == TrayUpdate.Show, "有新版本 with the workbench");
        Check(Shown(Says("error", status: "连接中断")).Update(false) == TrayUpdate.Check, "检查更新 while the connection is lost");
        foreach (var (name, change) in new (string, Action<TrayState>)[] {
            ("locked or first run", state => state.PageSays(Says("unknown", workbench: false, status: "已锁定"))),
            ("crashed", state => state.PageSays(Says("error", workbench: false, status: "界面异常"))),
            ("navigating", state => state.PageLeaves()),
            ("connecting", state => state.ShowConnecting()),
            ("a pending update", state => state.ShowChoice()),
            ("the error screen", state => state.ShowError()),
        })
            foreach (var newer in new[] { false, true })
            {
                // Open with the workbench: it goes, so the row does nothing,
                // and not something else. Back in time, it acts again.
                var update = Shown(Says("running"));
                var row = update.Update(newer);
                change(update);
                Check(update.Update(newer) == TrayUpdate.ReleasePage, "no release page: " + name);
                Check(update.StillOffered(row) == null, "the row acted without the workbench: " + name);
                // Open without it: the release page, also once it is back.
                row = update.Update(newer);
                Check(update.StillOffered(row) == TrayUpdate.ReleasePage, "the release page did not open: " + name);
                update.PageSays(Says("running")); update.ShowPage();
                Check(update.StillOffered(row) == TrayUpdate.ReleasePage, "the row changed once the workbench was back: " + name);
                Check(update.StillOffered(update.Update(newer)) == (newer ? TrayUpdate.Show : TrayUpdate.Check), "the workbench's row after " + name);
            }

        // A newer release stays offered until the App is current.
        string? release = null;
        void Update(string? phase, string? latest, string? expected)
        {
            release = TrayState.NewerRelease(release, phase, latest);
            Check(release == expected, $"newer release {release ?? "none"} after {phase}");
        }
        Update("checking", null, null);
        Update("failed", null, null);
        Update("manual", null, null);
        Update("available", "0.2.6", "0.2.6");
        Update("checking", "0.2.6", "0.2.6");
        Update("failed", null, "0.2.6");
        Update("waiting", "", "0.2.6");
        Update(null, null, "0.2.6");
        Update("available", "0.2.7", "0.2.7");
        Update("downloading", "0.2.7", "0.2.7");
        Update("failed", "0.2.7", "0.2.7");
        Update("ready", "0.2.7", "0.2.7");
        // "current" can still carry the version an earlier check found.
        Update("current", "0.2.7", null);
        Update("checking", "0.2.7", null);

        Console.WriteLine($"Windows tray state: {assertions} assertions passed.");
    }
}
