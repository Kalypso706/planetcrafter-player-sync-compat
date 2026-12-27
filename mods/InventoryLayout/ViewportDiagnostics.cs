using System.Text;

internal enum ViewportSkipReason
{
    None,
    MissingPanel,
    UnexpectedScrollView,
    NestedScrollViews,
    MissingCanvas,
    NonPrimaryDisplay,
    MissingCamera,
    ProjectionFailed,
    NoUsableHeight,
    InvalidScale
}

internal sealed class ViewportDiagnostics
{
    internal const int PairLimit = 24;
    const int TypeNameLimit = 64;
    readonly Entry[] entries = new Entry[PairLimit];
    int count;

    struct Entry
    {
        public string Window;
        public ViewportSkipReason Reason;
        public long Hits;
    }

    internal long Total { get; private set; }
    internal long Overflow { get; private set; }

    // Called on Unity's main thread. A new tracked pair merits a first-occurrence warning.
    internal bool Record(ViewportSkipReason reason, string typeName, out string window)
    {
        Total++;
        window = SafeTypeName(typeName);
        for (int i = 0; i < count; i++)
        {
            if (entries[i].Reason != reason || entries[i].Window != window)
                continue;
            entries[i].Hits++;
            return false;
        }

        if (count == entries.Length)
        {
            Overflow++;
            return false;
        }

        entries[count++] = new Entry { Window = window, Reason = reason, Hits = 1 };
        return true;
    }

    internal string FormatBreakdown()
    {
        if (count == 0) return "none";

        var text = new StringBuilder();
        for (int i = 0; i < count; i++)
        {
            if (i > 0) text.Append(',');
            var entry = entries[i];
            text.Append(entry.Window).Append('/').Append(entry.Reason).Append(':').Append(entry.Hits);
        }
        return text.ToString();
    }

    static string SafeTypeName(string name)
    {
        if (string.IsNullOrEmpty(name) || name.Length > TypeNameLimit)
            return "Unknown";

        foreach (char c in name)
        {
            if (!(c >= 'a' && c <= 'z') && !(c >= 'A' && c <= 'Z') && !(c >= '0' && c <= '9') && c != '_')
                return "Unknown";
        }
        return name;
    }
}
