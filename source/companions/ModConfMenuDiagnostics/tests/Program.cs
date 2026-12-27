using System;
using System.IO;
using System.Text;
using PlayerSync.Companion;

const string self = "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef";
const long now = 1700000000;
int checks = 0;

void Check(bool passed, string name)
{
    if (!passed)
        throw new Exception(name);
    checks++;
}

string Grant(string version, string baseline, string own, long expiry) =>
    $"{version}\n{baseline}\n{own}\n{expiry}\n";

string lease = Grant(LeaseGuard.Version, LeaseGuard.Original, self, now + 90);
Check(LeaseGuard.Validate(lease, self, now, out _), "valid 90 second lease");
Check(LeaseGuard.Validate(lease.Replace("\n", "\r\n"), self, now, out _), "Windows line endings");
Check(!LeaseGuard.Validate(lease + "\n", self, now, out _), "extra line refused");
Check(!LeaseGuard.Validate(Grant("0.2.0", LeaseGuard.Original, self, now + 50), self, now, out _), "other version refused");
Check(!LeaseGuard.Validate(Grant(LeaseGuard.Version, self, self, now + 50), self, now, out _), "newer original refused");
Check(!LeaseGuard.Validate(Grant(LeaseGuard.Version, LeaseGuard.Original, new string('f', 64), now + 50), self, now, out _), "other companion binary refused");
Check(!LeaseGuard.Validate(Grant(LeaseGuard.Version, LeaseGuard.Original, self, now), self, now, out _), "expired refused");
Check(!LeaseGuard.Validate(Grant(LeaseGuard.Version, LeaseGuard.Original, self, now + 91), self, now, out _), "overlong lease refused");
Check(!LeaseGuard.Validate(Grant(LeaseGuard.Version, LeaseGuard.Original, self, long.MaxValue), self, now, out _), "invalid time refused");
using (var stream = new MemoryStream(Encoding.UTF8.GetBytes("abc")))
    Check(LeaseGuard.Digest(stream) == "ba7816bf8f01cfea414140de5dae2223b00361a396177a9cb410ff61f20015ad", "hash exact bytes");

string fixture = Path.Combine(Path.GetTempPath(), Guid.NewGuid().ToString("N") + ".lease");
try
{
    Check(!LeaseGuard.TryRead(fixture, self, now, out _), "absent lease inactive");
    File.WriteAllText(fixture, lease);
    Check(LeaseGuard.TryRead(fixture, self, now, out _), "file lease detected");
    File.WriteAllText(fixture, new string('t', 513));
    Check(!LeaseGuard.TryRead(fixture, self, now, out _), "oversized lease refused");
}
finally
{
    File.Delete(fixture);
}
Console.WriteLine($"{checks} lease checks passed");
