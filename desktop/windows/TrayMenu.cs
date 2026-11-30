using System.ComponentModel;
using System.Drawing.Drawing2D;

namespace Cage.Windows;

internal enum TrayIconKind
{
    None,
    Open,
    CheckUpdates,
    About,
    Quit,
    Power,
    Download,
    Reload,
}

// Badge: a blue dot at the item's end (有新版本).
internal sealed record TrayItemMetadata(string SourceKey, TrayIconKind Icon, bool Destructive = false, bool Badge = false);

// The environment as the tray menu's header shows it (from the workbench page).
internal enum TrayEnvironment { Unknown, Running, Stopped, Starting, Stopping, Busy }

internal static class TrayMenuIcons
{
    internal static void Draw(Graphics graphics, TrayIconKind kind, RectangleF bounds, Color color, float scale)
    {
        if (kind == TrayIconKind.None || bounds.Width <= 0 || bounds.Height <= 0) return;

        float stroke = Math.Max(1.25f, 1.35f * scale);
        var prevSmoothing = graphics.SmoothingMode;
        var prevOffset = graphics.PixelOffsetMode;
        graphics.SmoothingMode = SmoothingMode.AntiAlias;
        graphics.PixelOffsetMode = PixelOffsetMode.HighQuality;
        try
        {
            using var pen = new Pen(color, stroke)
            {
                StartCap = LineCap.Round,
                EndCap = LineCap.Round,
                LineJoin = LineJoin.Round,
            };

            PointF Pt(float x, float y) => new(
                bounds.X + x / 16f * bounds.Width,
                bounds.Y + y / 16f * bounds.Height);

            RectangleF Rect(float x, float y, float w, float h) => new(
                bounds.X + x / 16f * bounds.Width,
                bounds.Y + y / 16f * bounds.Height,
                w / 16f * bounds.Width,
                h / 16f * bounds.Height);

            switch (kind)
            {
                case TrayIconKind.Open:
                {
                    using var frame = WindowChrome.CreateRoundedRectPath(
                        Rect(2f, 3f, 12f, 10f),
                        2f / 16f * bounds.Width);
                    graphics.DrawPath(pen, frame);
                    graphics.DrawLine(pen, Pt(2.3f, 6.2f), Pt(13.7f, 6.2f));
                    break;
                }
                case TrayIconKind.CheckUpdates:
                {
                    var arcRect = Rect(2.5f, 2.5f, 11f, 11f);
                    graphics.DrawArc(pen, arcRect, -145f, 115f);
                    graphics.DrawLines(pen, [Pt(12.6f, 2.85f), Pt(12.76f, 5.25f), Pt(10.36f, 5.1f)]);
                    graphics.DrawArc(pen, arcRect, 35f, 115f);
                    graphics.DrawLines(pen, [Pt(3.4f, 13.15f), Pt(3.24f, 10.75f), Pt(5.64f, 10.9f)]);
                    break;
                }
                case TrayIconKind.About:
                {
                    graphics.DrawEllipse(pen, Rect(2.2f, 2.2f, 11.6f, 11.6f));
                    graphics.DrawLine(pen, Pt(8f, 7.6f), Pt(8f, 11.2f));
                    float dotRadius = Math.Max(0.85f, 0.85f / 16f * bounds.Width);
                    var center = Pt(8f, 5f);
                    using var dotBrush = new SolidBrush(color);
                    graphics.FillEllipse(dotBrush,
                        center.X - dotRadius, center.Y - dotRadius,
                        dotRadius * 2f, dotRadius * 2f);
                    break;
                }
                case TrayIconKind.Quit:
                {
                    graphics.DrawLines(pen, [Pt(6.8f, 2.6f), Pt(3.8f, 2.6f), Pt(3.8f, 13.4f), Pt(6.8f, 13.4f)]);
                    graphics.DrawLine(pen, Pt(6.8f, 8f), Pt(13.2f, 8f));
                    graphics.DrawLines(pen, [Pt(10.6f, 5.4f), Pt(13.2f, 8f), Pt(10.6f, 10.6f)]);
                    break;
                }
                case TrayIconKind.Power:
                {
                    graphics.DrawLine(pen, Pt(8f, 2.4f), Pt(8f, 7.4f));
                    // An open ring, its gap at the top around the stem.
                    graphics.DrawArc(pen, Rect(3.2f, 3.8f, 9.6f, 9.6f), -50f, 280f);
                    break;
                }
                case TrayIconKind.Download:
                {
                    graphics.DrawLine(pen, Pt(8f, 2.6f), Pt(8f, 10.2f));
                    graphics.DrawLines(pen, [Pt(5f, 7.4f), Pt(8f, 10.3f), Pt(11f, 7.4f)]);
                    graphics.DrawLine(pen, Pt(3f, 13.2f), Pt(13f, 13.2f));
                    break;
                }
                case TrayIconKind.Reload:
                {
                    graphics.DrawArc(pen, Rect(3f, 3f, 10f, 10f), -40f, 310f);
                    graphics.DrawLines(pen, [Pt(13.3f, 2.6f), Pt(13.3f, 5.5f), Pt(10.4f, 5.5f)]);
                    break;
                }
            }
        }
        finally
        {
            graphics.SmoothingMode = prevSmoothing;
            graphics.PixelOffsetMode = prevOffset;
        }
    }
}

// The tray menu's header: logo, Cage [lite], version, and below them the
// environment's state as the sidebar names it. Not clickable (user,
// 2026-12-01: design A).
internal sealed class TrayHeaderItem : ToolStripItem
{
    internal const int HeightDip = 56;
    private const int LeftDip = 16, RightDip = 18, LogoDip = 30, GapDip = 11;

    [DesignerSerializationVisibility(DesignerSerializationVisibility.Hidden)] internal string Version { get; set; } = "";
    [DesignerSerializationVisibility(DesignerSerializationVisibility.Hidden)] internal string Status { get; set; } = "";
    [DesignerSerializationVisibility(DesignerSerializationVisibility.Hidden)] internal TrayEnvironment Environment { get; set; }

    public override bool CanSelect => false;

    private static Font NameFont(Font menu) => new(menu.FontFamily, 10f, FontStyle.Bold, GraphicsUnit.Point);
    private static Font TagFont(Font menu) => new(menu.FontFamily, 6.5f, FontStyle.Regular, GraphicsUnit.Point);
    private static Font SmallFont(Font menu) => new(menu.FontFamily, 9f, FontStyle.Regular, GraphicsUnit.Point);
    private const TextFormatFlags Flags = TextFormatFlags.SingleLine | TextFormatFlags.NoPrefix | TextFormatFlags.NoPadding;

    // The width the header needs, in device pixels.
    internal int PreferredWidth(Font menu, float scale)
    {
        using var name = NameFont(menu);
        using var tag = TagFont(menu);
        using var small = SmallFont(menu);
        var top = TextRenderer.MeasureText("Cage", name, Size.Empty, Flags).Width + TextRenderer.MeasureText("lite", tag, Size.Empty, Flags).Width
            + (int)(14 * scale) + TextRenderer.MeasureText(Version, small, Size.Empty, Flags).Width + (int)(16 * scale);
        var bottom = (int)(14 * scale) + TextRenderer.MeasureText(Status, small, Size.Empty, Flags).Width;
        return (int)((LeftDip + LogoDip + GapDip + RightDip) * scale) + Math.Max(top, bottom);
    }

    protected override void OnPaint(PaintEventArgs e)
    {
        if (Owner is not TrayMenu menu) return;
        var palette = menu.Palette;
        var contrast = SystemInformation.HighContrast;
        var ink = contrast ? SystemColors.MenuText : palette.MenuForeground;
        var muted = contrast ? SystemColors.GrayText : palette.IconMuted;
        var scale = Math.Max(1f, menu.DeviceDpi / 96f);
        var g = e.Graphics;
        g.SmoothingMode = SmoothingMode.None;

        float left = LeftDip * scale, logo = LogoDip * scale;
        var logoTop = (Height - logo) / 2f;
        DrawLogo(g, new RectangleF(left, logoTop, logo, logo), ink);

        using var name = NameFont(menu.Font);
        using var tag = TagFont(menu.Font);
        using var small = SmallFont(menu.Font);
        var x = (int)(left + logo + GapDip * scale);
        var nameSize = TextRenderer.MeasureText(g, "Cage", name, Size.Empty, Flags);
        var lineTop = (int)(logoTop - 1 * scale);
        TextRenderer.DrawText(g, "Cage", name, new Point(x, lineTop), ink, Flags);
        // The edition in a small framed tag, as ProductName draws it.
        var tagSize = TextRenderer.MeasureText(g, "lite", tag, Size.Empty, Flags);
        var tagBox = new Rectangle(x + nameSize.Width + (int)(4 * scale), lineTop + (nameSize.Height - tagSize.Height) / 2 - (int)scale,
            tagSize.Width + (int)(6 * scale), tagSize.Height + (int)(2 * scale));
        using (var border = new Pen(contrast ? SystemColors.GrayText : palette.Border, 1f))
        using (var path = WindowChrome.CreateRoundedRectPath(new RectangleF(tagBox.X + 0.5f, tagBox.Y + 0.5f, tagBox.Width - 1, tagBox.Height - 1), 3 * scale))
        {
            g.SmoothingMode = SmoothingMode.AntiAlias;
            g.DrawPath(border, path);
            g.SmoothingMode = SmoothingMode.None;
        }
        TextRenderer.DrawText(g, "lite", tag, new Point(tagBox.X + (int)(3 * scale), tagBox.Y + (int)scale), muted, Flags);
        var versionSize = TextRenderer.MeasureText(g, Version, small, Size.Empty, Flags);
        TextRenderer.DrawText(g, Version, small, new Point(Width - (int)(RightDip * scale) - versionSize.Width, lineTop + (nameSize.Height - versionSize.Height) / 2), muted, Flags);

        var statusTop = lineTop + nameSize.Height + (int)(3 * scale);
        var statusSize = TextRenderer.MeasureText(g, Status, small, Size.Empty, Flags);
        var dot = 8 * scale;
        var dotBox = new RectangleF(x, statusTop + (statusSize.Height - dot) / 2f, dot, dot);
        g.SmoothingMode = SmoothingMode.AntiAlias;
        switch (Environment)
        {
            case TrayEnvironment.Running:
                using (var green = new SolidBrush(contrast ? SystemColors.Highlight : palette.Dark ? Color.FromArgb(0x70, 0xbf, 0x56) : Color.FromArgb(0x35, 0x7c, 0x3c)))
                    g.FillEllipse(green, dotBox);
                break;
            case TrayEnvironment.Starting or TrayEnvironment.Stopping or TrayEnvironment.Busy:
                using (var arc = new Pen(muted, 1.5f * scale) { StartCap = LineCap.Round, EndCap = LineCap.Round })
                    g.DrawArc(arc, RectangleF.Inflate(dotBox, -0.75f * scale, -0.75f * scale), -90f, 270f);
                break;
            default:
                using (var ring = new Pen(muted, 1.4f * scale))
                    g.DrawEllipse(ring, RectangleF.Inflate(dotBox, -0.7f * scale, -0.7f * scale));
                break;
        }
        g.SmoothingMode = SmoothingMode.None;
        TextRenderer.DrawText(g, Status, small, new Point(x + (int)(14 * scale), statusTop), muted, Flags);
    }

    // The Cage mark on the 100-unit grid of ui/src/cage-logo.jsx: the cage in
    // the menu's ink, the crab in its own colours.
    private static void DrawLogo(Graphics g, RectangleF box, Color cage)
    {
        var k = box.Width / 100f;
        RectangleF R(float x, float y, float w, float h) => new(box.X + x * k, box.Y + y * k, w * k, h * k);
        using var crab = new SolidBrush(Color.FromArgb(0xee, 0x6e, 0x45));
        using var eyes = new SolidBrush(Color.FromArgb(0x28, 0x28, 0x28));
        using var ink = new SolidBrush(cage);
        g.FillRectangles(crab, [R(20.5f, 29.5f, 59.2f, 37f), R(12.5f, 47.5f, 8.5f, 10f), R(79.2f, 47.5f, 8.3f, 10f),
            R(24.8f, 66f, 4.6f, 9f), R(36.5f, 66f, 5.8f, 9f), R(57.3f, 66f, 5.9f, 9f), R(70.6f, 66f, 4.6f, 9f)]);
        g.FillRectangles(eyes, [R(36.5f, 37.2f, 5.6f, 10.3f), R(58f, 37.2f, 5.6f, 10.3f)]);
        // The frame: a 7.2-unit stroke around (7.3, 12.3, 85.4, 73.6), then the two bars.
        g.FillRectangles(ink, [R(3.7f, 8.7f, 92.6f, 7.2f), R(3.7f, 82.3f, 92.6f, 7.2f), R(3.7f, 8.7f, 7.2f, 80.8f), R(89.1f, 8.7f, 7.2f, 80.8f),
            R(29f, 12f, 5.8f, 74f), R(65.2f, 12f, 5.8f, 74f)]);
    }
}

internal sealed class TrayMenu : ContextMenuStrip
{
    internal const int OuterPadDip = 5;
    private const int ItemMarginDip = 1;
    private const int LeftPadDip = 11;
    private const int IconSizeDip = 15;
    private const int IconGapDip = 10;
    private const int RightPadDip = 14;
    private const int MinTotalWidthDip = 214;
    private const int MinItemHeightDip = 34;
    private const int ItemVerticalPadDip = 14;
    private const int SeparatorHeightDip = 11;

    private readonly Font menuFont;
    private WindowChrome? activeChrome;

    internal bool RoundedWindowFrame { get; private set; }

    public TrayMenu()
    {
        ShowImageMargin = false;
        ShowCheckMargin = false;
        DropShadowEnabled = true;
        var baseFont = SystemFonts.MenuFont ?? DefaultFont;
        menuFont = new Font(baseFont.FontFamily, 9.5f, FontStyle.Regular, GraphicsUnit.Point);
        Font = menuFont;
    }

    internal static (RectangleF IconRect, Rectangle TextRect) ComputeItemRects(
        Size itemSize, float scale, bool rightToLeft) =>
        ComputeItemRects(new Rectangle(Point.Empty, itemSize), itemSize.Width, scale, rightToLeft);

    internal static (RectangleF IconRect, Rectangle TextRect) ComputeItemRects(
        Rectangle itemBounds, int menuWidth, float scale, bool rightToLeft)
    {
        float outerPad = OuterPadDip * scale;
        float pillLeft = outerPad - itemBounds.X;
        float pillRight = menuWidth - outerPad - itemBounds.X;
        float leftPad = LeftPadDip * scale;
        float iconSize = IconSizeDip * scale;
        float gap = IconGapDip * scale;
        float rightPad = RightPadDip * scale;
        float iconY = (itemBounds.Height - iconSize) / 2f;

        if (!rightToLeft)
        {
            var iconRect = new RectangleF(pillLeft + leftPad, iconY, iconSize, iconSize);
            int textX = (int)Math.Round(pillLeft + leftPad + iconSize + gap);
            int textRight = Math.Max(textX, (int)Math.Round(pillRight - rightPad));
            var textRect = new Rectangle(textX, 0, Math.Max(0, textRight - textX), itemBounds.Height);
            return (iconRect, textRect);
        }
        else
        {
            float iconX = pillRight - leftPad - iconSize;
            var iconRect = new RectangleF(iconX, iconY, iconSize, iconSize);
            int textLeft = (int)Math.Round(pillLeft + rightPad);
            int textRight = Math.Max(textLeft, (int)Math.Round(iconX - gap));
            var textRect = new Rectangle(textLeft, 0, Math.Max(0, textRight - textLeft), itemBounds.Height);
            return (iconRect, textRect);
        }
    }

    internal MenuPalette Palette => (activeChrome ?? WindowChrome.SystemDefault()).Palette;

    internal void AttachChrome(WindowChrome chrome)
    {
        activeChrome = chrome;
        ApplyNativeFrame();
    }

    internal void ApplyNativeFrame()
    {
        if (!IsHandleCreated) return;
        (activeChrome ?? WindowChrome.SystemDefault()).ApplyDropDownFrame(Handle, out var rounded);
        RoundedWindowFrame = rounded;
    }

    protected override void OnHandleCreated(EventArgs e)
    {
        base.OnHandleCreated(e);
        ApplyNativeFrame();
    }

    protected override void OnOpening(CancelEventArgs e)
    {
        base.OnOpening(e);
        ApplyNativeFrame();
        LayoutItems();
    }

    private void LayoutItems()
    {
        bool highContrast = SystemInformation.HighContrast;
        int outerPad = LogicalToDeviceUnits(OuterPadDip);
        int itemMargin = LogicalToDeviceUnits(ItemMarginDip);
        int minTotalWidth = LogicalToDeviceUnits(MinTotalWidthDip);
        int minItemHeight = LogicalToDeviceUnits(MinItemHeightDip);
        int separatorHeight = LogicalToDeviceUnits(SeparatorHeightDip);
        int horizontalChrome = LogicalToDeviceUnits(OuterPadDip * 2 + LeftPadDip + IconSizeDip + IconGapDip + RightPadDip);
        int verticalPad = LogicalToDeviceUnits(ItemVerticalPadDip);

        SuspendLayout();
        try
        {
            MinimumSize = Size.Empty;
            MaximumSize = Size.Empty;
            Padding = new Padding(0, outerPad, 0, outerPad);

            int totalWidth = minTotalWidth;
            int maxTextHeight = 0;

            if (highContrast)
            {
                var hcPad = new Padding(LogicalToDeviceUnits(12), LogicalToDeviceUnits(7),
                    LogicalToDeviceUnits(12), LogicalToDeviceUnits(7));
                foreach (ToolStripItem item in Items)
                {
                    if (item is ToolStripSeparator || item is TrayHeaderItem) continue;
                    item.Padding = hcPad;
                    item.AutoSize = true;
                    var preferred = item.GetPreferredSize(Size.Empty);
                    totalWidth = Math.Max(totalWidth, preferred.Width + outerPad * 2);
                    maxTextHeight = Math.Max(maxTextHeight, preferred.Height);
                }
            }
            else
            {
                const TextFormatFlags measureFlags = TextFormatFlags.SingleLine
                    | TextFormatFlags.NoPrefix
                    | TextFormatFlags.NoPadding;
                foreach (ToolStripItem item in Items)
                {
                    if (item is ToolStripSeparator) continue;
                    item.Padding = Padding.Empty;
                    if (item is TrayHeaderItem header)
                    {
                        if (header.Available) totalWidth = Math.Max(totalWidth, header.PreferredWidth(Font, DeviceDpi / 96f));
                        continue;
                    }
                    var measured = TextRenderer.MeasureText(item.Text ?? "", Font, Size.Empty, measureFlags);
                    totalWidth = Math.Max(totalWidth, measured.Width + horizontalChrome);
                    maxTextHeight = Math.Max(maxTextHeight, measured.Height);
                }
            }

            int itemHeight = highContrast
                ? Math.Max(minItemHeight, maxTextHeight)
                : Math.Max(minItemHeight, maxTextHeight + verticalPad);

            ToolStripItem? firstVisible = null;
            ToolStripItem? lastVisible = null;
            foreach (ToolStripItem item in Items)
            {
                if (!item.Available) continue;
                firstVisible ??= item;
                lastVisible = item;
            }

            foreach (ToolStripItem item in Items)
            {
                int height = item is ToolStripSeparator ? separatorHeight
                    : item is TrayHeaderItem ? LogicalToDeviceUnits(TrayHeaderItem.HeightDip) : itemHeight;
                int topMargin = ReferenceEquals(item, firstVisible) ? outerPad : itemMargin;
                int bottomMargin = ReferenceEquals(item, lastVisible) ? outerPad : itemMargin;
                item.Margin = new Padding(0, topMargin, 0, bottomMargin);
                item.AutoSize = false;
                item.Size = new Size(totalWidth, height);
            }

            MinimumSize = new Size(totalWidth, 0);
            MaximumSize = new Size(totalWidth, 0);
        }
        finally
        {
            ResumeLayout(true);
        }
    }

    protected override void Dispose(bool disposing)
    {
        if (disposing) menuFont.Dispose();
        base.Dispose(disposing);
    }
}
