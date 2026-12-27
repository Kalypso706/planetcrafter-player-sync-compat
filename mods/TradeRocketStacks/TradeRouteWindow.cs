using System;
using System.Collections.Generic;
using System.Globalization;
using System.Linq;
using System.Reflection;
using System.Threading.Tasks;
using BepInEx.Configuration;
using BepInEx.Logging;
using SpaceCraft;
using Unity.Netcode;
using UnityEngine;
using UnityEngine.EventSystems;
using UnityEngine.UI;

namespace TradeRocketStacks
{
    internal sealed class TradeRouteWindow : IDisposable
    {
        private const string Section = "Bulk Feed";
        private const int MaxRoutes = 8;
        private const int MaxItems = 32;
        private const int MaxNearby = 24;

        private static readonly string[] Modes =
            { "All eligible cargo", "Match both Demand filters", "Choose items" };

        private static readonly string[] LimitKeys =
        {
            "ReservePerGroup", "StartAtAvailable", "DestinationItemLimit",
            "IntervalSeconds", "IdleLaunchAfterSeconds", "MinLaunchItems"
        };

        private static readonly string[] LimitLabels =
        {
            "Keep per item", "Start when available", "Max cargo (0 = stack capacity)",
            "Check interval (seconds)", "Auto-launch after idle (0 = off)", "Minimum cargo to launch"
        };

        private sealed class DraftRoute
        {
            internal int Source;
            internal int Destination;
            internal int Mode;
            internal readonly HashSet<string> Items = new HashSet<string>(StringComparer.Ordinal);

            internal string Encode()
            {
                string selector = Mode == 0 ? "*" : Mode == 1 ? "&" :
                    string.Join(",", Items.OrderBy(item => item, StringComparer.Ordinal));
                return FormattableString.Invariant($"{Source}>{Destination}:{selector}");
            }
        }

        private sealed class Choice
        {
            internal int Id;
            internal float Distance;
            internal string Caption;
        }

        private readonly ConfigFile config;
        private readonly ManualLogSource log;
        private readonly Func<bool> menuOpen;
        private readonly Func<GameObject> menuRoot;
        private readonly List<DraftRoute> routes = new List<DraftRoute>(MaxRoutes);
        private readonly List<Choice> exchanges = new List<Choice>(MaxNearby);
        private readonly List<Choice> trades = new List<Choice>(MaxNearby);
        private readonly List<KeyValuePair<string, string>> commodities = new List<KeyValuePair<string, string>>();
        private readonly string[] limits = new string[LimitKeys.Length];
        private readonly ConfigEntryBase[] limitEntries = new ConfigEntryBase[LimitKeys.Length];
        private readonly object[] lastLimits = new object[LimitKeys.Length];
        private readonly object[] nextLimits = new object[LimitKeys.Length];
        private ConfigEntry<bool> liveEnabled;
        private ConfigEntry<string> liveRoute;
        private GameObject shield;
        private GameObject root;
        private GUIStyle header;
        private GUIStyle help;
        private Vector2 scroll;
        private string status;
        private string filter = "";
        private string lastRoute;
        private bool lastEnabled;
        private bool draftEnabled;
        private bool shown;
        private bool openRequested;
        private bool scanRequested;
        private bool review;
        private bool limitsTab;
        private int editIndex;
        private int pickEndpoint;
        private Task saveTask;
        private int opened, rejected, scans, saved, cancelled, saveErrors;

        internal TradeRouteWindow(ConfigFile config, ManualLogSource log, Func<bool> menuOpen, Func<GameObject> menuRoot)
        {
            this.config = config;
            this.log = log;
            this.menuOpen = menuOpen;
            this.menuRoot = menuRoot;
        }

        internal static GameObject FindMenuRoot(Type menuCore)
        {
            const BindingFlags instance = BindingFlags.Instance | BindingFlags.Public | BindingFlags.NonPublic;
            var panel = menuCore.GetField("_panel", BindingFlags.Static | BindingFlags.NonPublic)?.GetValue(null);
            return panel?.GetType().GetField("_root", instance)?.GetValue(panel) as GameObject;
        }

        internal void Open() => openRequested = true;

        internal void Tick()
        {
            if (saveTask != null && saveTask.IsCompleted)
            {
                if (saveTask.IsFaulted)
                {
                    saveErrors++;
                    status = "Settings are active for this run. Saving to disk failed.";
                    log.LogWarning($"Trade route settings could not be written. errors={saveErrors} kind={saveTask.Exception.GetBaseException().GetType().Name}");
                }
                else
                {
                    status = "Trade routes saved.";
                    log.LogInfo($"Trade route settings saved. saves={++saved} routes={routes.Count} enabled={lastEnabled}");
                }
                saveTask = null;
            }

            if (shown && (!menuOpen() || !CanEdit() || !root || !shield || !root.activeInHierarchy))
                Close();

            if (openRequested)
            {
                openRequested = false;
                if (!shown && saveTask == null)
                    BeginEdit();
            }

            if (!shown)
                return;
            shield.transform.SetAsLastSibling();
            if (EventSystem.current && EventSystem.current.currentSelectedGameObject)
                EventSystem.current.SetSelectedGameObject(null);

            if (scanRequested)
            {
                scanRequested = false;
                RefreshChoices();
            }
        }

        private static bool CanEdit()
        {
            var network = NetworkManager.Singleton;
            return network != null && network.IsListening && network.IsServer &&
                WorldObjectsHandler.Instance != null;
        }

        private void BeginEdit()
        {
            try
            {
                if (!menuOpen() || !CanEdit() || !ReadSettings())
                {
                    Reject("Open the route editor on the host while a world is loaded.");
                    return;
                }
                root = menuRoot();
                if (!root || !(root.transform is RectTransform) ||
                    !root.GetComponent<Canvas>() || !root.GetComponent<GraphicRaycaster>())
                {
                    Reject("The ModConfMenu input surface is unavailable. Use its Bulk Feed settings.");
                    return;
                }
                shield = new GameObject("Trade route input shield", typeof(RectTransform), typeof(Image));
                var bounds = shield.GetComponent<RectTransform>();
                bounds.SetParent(root.transform, false);
                bounds.anchorMin = Vector2.zero;
                bounds.anchorMax = Vector2.one;
                bounds.offsetMin = Vector2.zero;
                bounds.offsetMax = Vector2.zero;
                bounds.SetAsLastSibling();
                var image = shield.GetComponent<Image>();
                image.color = Color.clear;
                image.canvasRenderer.cullTransparentMesh = false;
                image.raycastTarget = true;

                shown = true;
                review = limitsTab = false;
                editIndex = pickEndpoint = 0;
                filter = "";
                scroll = Vector2.zero;
                scanRequested = true;
                opened++;
            }
            catch (Exception ex)
            {
                Reject("Could not open the trade route editor. " + ex.GetType().Name);
                Close();
            }
        }

        private bool ReadSettings()
        {
            if (!config.TryGetEntry(Section, "Enabled", out liveEnabled) ||
                !config.TryGetEntry(Section, "Route", out liveRoute))
                return false;

            for (int i = 0; i < LimitKeys.Length; ++i)
            {
                var key = new ConfigDefinition(Section, LimitKeys[i]);
                if (!config.TryGetEntry(key, out ConfigEntry<int> integer))
                {
                    if (!config.TryGetEntry(key, out ConfigEntry<float> number))
                        return false;
                    limitEntries[i] = number;
                }
                else
                    limitEntries[i] = integer;

                lastLimits[i] = limitEntries[i].BoxedValue;
                limits[i] = Convert.ToString(lastLimits[i], CultureInfo.InvariantCulture);
            }

            lastRoute = liveRoute.Value;
            draftEnabled = lastEnabled = liveEnabled.Value;
            status = null;
            routes.Clear();
            if (string.IsNullOrWhiteSpace(lastRoute))
                return true;
            if (BulkFeedRoute.ParseList(lastRoute) == null)
            {
                status = "The current route setting is invalid. Build a new route list to replace it.";
                return true;
            }
            foreach (string encoded in lastRoute.Split(';'))
            {
                string[] routeAndItems = encoded.Split(':');
                string[] endpoints = routeAndItems[0].Split('>');
                string selector = routeAndItems[1].Trim();
                var route = new DraftRoute
                {
                    Source = int.Parse(endpoints[0].Trim(), CultureInfo.InvariantCulture),
                    Destination = int.Parse(endpoints[1].Trim(), CultureInfo.InvariantCulture),
                    Mode = selector == "*" ? 0 : selector == "&" ? 1 : 2
                };
                if (route.Mode == 2)
                    route.Items.UnionWith(selector.Split(',').Select(item => item.Trim()));
                routes.Add(route);
            }
            return true;
        }

        private void RefreshChoices()
        {
            try
            {
                exchanges.Clear();
                trades.Clear();
                commodities.Clear();
                var planet = Managers.GetManager<PlanetLoader>()?.GetCurrentPlanetData();
                var player = Managers.GetManager<PlayersManager>()?.GetActivePlayerController();
                if (planet == null || !player)
                {
                    status = "Load a world and stand near the rockets before picking endpoints.";
                    return;
                }
                int planetHash = planet.GetPlanetHash();
                Vector3 origin = player.transform.position;
                foreach (var machine in UnityEngine.Object.FindObjectsByType<MachineRocketBackAndForth>(FindObjectsSortMode.None))
                {
                    var item = machine.GetComponent<WorldObjectAssociated>()?.GetWorldObject();
                    if (item == null || !item.GetIsPlaced() || item.GetPlanetHash() != planetHash)
                        continue;
                    if (machine is MachineRocketBackAndForthTrade)
                        AddChoice(trades, item, origin);
                    else if (machine is MachineRocketBackAndForthInterplanetaryExchange && item.GetPlanetLinkedHash() == 0)
                        AddChoice(exchanges, item, origin);
                }
                exchanges.Sort(CompareChoices);
                trades.Sort(CompareChoices);
                foreach (var group in GroupsHandler.GetAllGroups())
                {
                    if (!(group is GroupItem item) || item.GetCantBeDestroyed() ||
                        group.GetTradeValue() <= 0 || group.GetTradeCategory() != DataConfig.TradeCategory.Null ||
                        !group.GetUnlockingInfos().GetIsUnlocked(checkIfAvailableOnCurrentPlanet: true))
                        continue;
                    commodities.Add(new KeyValuePair<string, string>(group.GetId(), Readable.GetGroupName(group)));
                }
                commodities.Sort((a, b) => StringComparer.CurrentCultureIgnoreCase.Compare(a.Value, b.Value));
                log.LogInfo($"Trade route choices refreshed. scans={++scans} exchanges={exchanges.Count} tradeRockets={trades.Count} eligibleItems={commodities.Count}");
            }
            catch (Exception ex)
            {
                exchanges.Clear();
                trades.Clear();
                commodities.Clear();
                Reject("The game could not list the nearby rockets. " + ex.GetType().Name);
                status = "Could not list nearby rockets. Reopen the editor after loading the world.";
            }
        }

        private static int CompareChoices(Choice a, Choice b)
        {
            int order = a.Distance.CompareTo(b.Distance);
            return order != 0 ? order : a.Id.CompareTo(b.Id);
        }

        private static void AddChoice(List<Choice> choices, WorldObject item, Vector3 origin)
        {
            float distance = Vector3.Distance(origin, item.GetPosition());
            if (distance > 800)
                return;

            var position = item.GetPosition();
            string name = item.GetText();
            if (string.IsNullOrWhiteSpace(name))
                name = Readable.GetGroupName(item.GetGroup());
            if (name.Length > 45)
                name = name.Substring(0, 45);
            var choice = new Choice
            {
                Id = item.GetId(),
                Distance = distance,
                Caption = $"{name}  ·  {distance:0} m  ·  {position.x:0}, {position.z:0}"
            };
            if (choices.Count == MaxNearby)
            {
                int farthest = 0;
                for (int i = 1; i < choices.Count; ++i)
                    if (CompareChoices(choices[i], choices[farthest]) > 0)
                        farthest = i;
                if (CompareChoices(choice, choices[farthest]) < 0)
                    choices[farthest] = choice;
                return;
            }
            choices.Add(choice);
        }

        internal void Draw()
        {
            if (!shown || !shield || !menuOpen())
                return;

            if (header == null)
            {
                header = new GUIStyle(GUI.skin.label) { fontSize = 22, fontStyle = FontStyle.Bold };
                header.normal.textColor = new Color(0.63f, 0.92f, 0.96f);
                help = new GUIStyle(GUI.skin.label) { wordWrap = true, richText = false };
            }

            float width = Mathf.Min(710, Screen.width - 28);
            float height = Mathf.Min(670, Screen.height - 24);
            if (width < 400 || height < 340)
                return;

            int previousDepth = GUI.depth;
            Color previousColor = GUI.color;
            GUI.depth = -110;
            GUI.color = new Color(0.045f, 0.105f, 0.14f, 0.99f);
            var bounds = new Rect((Screen.width - width) / 2, (Screen.height - height) / 2, width, height);
            GUI.DrawTexture(bounds, Texture2D.whiteTexture);
            GUI.color = Color.white;
            GUILayout.BeginArea(new Rect(bounds.x + 16, bounds.y + 10, width - 32, height - 20));
            GUILayout.BeginHorizontal();
            GUILayout.Label("Trade routes", header);
            GUILayout.FlexibleSpace();
            bool close = GUILayout.Button("X", GUILayout.Width(36), GUILayout.Height(28));
            GUILayout.EndHorizontal();

            GUI.enabled = saveTask == null;
            GUILayout.Label("Drones → Exchange Rocket → Trade Rocket", help);
            if (review)
                DrawReview();
            else
            {
                GUILayout.BeginHorizontal();
                if (GUILayout.Toggle(!limitsTab, "Routes", GUI.skin.button) && limitsTab)
                    SwitchTab(false);
                if (GUILayout.Toggle(limitsTab, "Timing and limits", GUI.skin.button) && !limitsTab)
                    SwitchTab(true);
                GUILayout.EndHorizontal();
                scroll = GUILayout.BeginScrollView(scroll);
                if (limitsTab)
                    DrawLimits();
                else
                    DrawRoutes();
                GUILayout.EndScrollView();
                draftEnabled = GUILayout.Toggle(draftEnabled, "Enable bulk feeding");
                if (GUILayout.Button("Review changes", GUILayout.Height(28)))
                {
                    review = true;
                    status = null;
                }
            }

            if (status != null)
                GUILayout.Label(status, help);
            GUILayout.EndArea();
            GUI.enabled = true;
            GUI.color = previousColor;
            GUI.depth = previousDepth;
            if (close)
                Close();
        }

        private void SwitchTab(bool showLimits)
        {
            limitsTab = showLimits;
            scroll = Vector2.zero;
            pickEndpoint = 0;
        }

        private void DrawRoutes()
        {
            GUILayout.Label("Routes higher in the list have priority.", help);
            for (int i = 0; i < routes.Count; ++i)
            {
                DraftRoute route = routes[i];
                GUILayout.BeginHorizontal();
                bool selected = GUILayout.Toggle(i == editIndex,
                    $"{i + 1}. {Describe(exchanges, route.Source)} → {Describe(trades, route.Destination)}", GUI.skin.button);
                bool up = i > 0 && GUILayout.Button("Up", GUILayout.Width(40));
                bool down = i + 1 < routes.Count && GUILayout.Button("Down", GUILayout.Width(50));
                GUILayout.EndHorizontal();

                if (selected && i != editIndex)
                {
                    editIndex = i;
                    pickEndpoint = 0;
                }
                if (up || down)
                {
                    int destination = up ? i - 1 : i + 1;
                    routes[i] = routes[destination];
                    routes[destination] = route;
                    editIndex = destination;
                    break;
                }
            }

            if (routes.Count < MaxRoutes && GUILayout.Button("Add route"))
            {
                routes.Add(new DraftRoute());
                editIndex = routes.Count - 1;
                pickEndpoint = 0;
            }
            if (routes.Count == 0)
                return;

            DraftRoute current = routes[editIndex];
            GUILayout.Space(6);
            GUILayout.BeginHorizontal();
            if (GUILayout.Button("Choose Exchange Rocket"))
                pickEndpoint = pickEndpoint == 1 ? 0 : 1;
            if (GUILayout.Button("Choose Trade Rocket"))
                pickEndpoint = pickEndpoint == 2 ? 0 : 2;
            if (GUILayout.Button("Refresh nearby", GUILayout.Width(110)))
                scanRequested = true;
            GUILayout.EndHorizontal();

            if (pickEndpoint != 0)
            {
                var choices = pickEndpoint == 1 ? exchanges : trades;
                if (choices.Count == 0)
                    GUILayout.Label("No eligible rockets nearby.", help);
                foreach (Choice choice in choices)
                {
                    if (!GUILayout.Button(choice.Caption))
                        continue;
                    if (pickEndpoint == 1)
                        current.Source = choice.Id;
                    else
                        current.Destination = choice.Id;
                    pickEndpoint = 0;
                }
            }

            GUILayout.Space(6);
            GUILayout.Label("Item selection", help);
            current.Mode = GUILayout.Toolbar(current.Mode, Modes);
            if (current.Mode == 2)
            {
                filter = GUILayout.TextField(filter, 48);
                GUILayout.Label($"Filter by item name. {current.Items.Count} selected.", help);
                foreach (var commodity in commodities)
                {
                    if (commodity.Value.IndexOf(filter, StringComparison.CurrentCultureIgnoreCase) < 0 &&
                        commodity.Key.IndexOf(filter, StringComparison.OrdinalIgnoreCase) < 0)
                        continue;
                    bool had = current.Items.Contains(commodity.Key);
                    bool selected = GUILayout.Toggle(had, commodity.Value);
                    if (selected && !had && current.Items.Count < MaxItems)
                        current.Items.Add(commodity.Key);
                    else if (!selected && had)
                        current.Items.Remove(commodity.Key);
                }
                if (current.Items.Count > 0 && GUILayout.Button("Clear selected items"))
                    current.Items.Clear();
            }
            if (GUILayout.Button("Remove this route"))
            {
                routes.RemoveAt(editIndex);
                editIndex = Mathf.Max(0, Mathf.Min(editIndex, routes.Count - 1));
                pickEndpoint = 0;
            }
        }

        private static string Describe(List<Choice> choices, int id)
        {
            if (id <= 0)
                return "Pick rocket";
            return choices.Find(choice => choice.Id == id)?.Caption ?? $"Rocket #{id}";
        }

        private void DrawLimits()
        {
            GUILayout.Label("These settings apply to all routes. Quantities are individual items.", help);
            for (int i = 0; i < limits.Length; ++i)
            {
                GUILayout.BeginHorizontal();
                GUILayout.Label(LimitLabels[i], help);
                limits[i] = GUILayout.TextField(limits[i], 10, GUILayout.Width(90));
                GUILayout.EndHorizontal();
                GUILayout.Space(5);
            }
        }

        private void DrawReview()
        {
            scroll = GUILayout.BeginScrollView(scroll);
            GUILayout.Label(draftEnabled
                ? "Saving will enable bulk feeding. Eligible cargo may be sold when auto-launch is enabled on the Trade Rocket."
                : "Bulk feeding will be off. Route and timing settings will be saved.", help);
            foreach (DraftRoute route in routes)
                GUILayout.Label($"{Describe(exchanges, route.Source)} → {Describe(trades, route.Destination)}\n{Modes[route.Mode]}", help);
            GUILayout.EndScrollView();
            GUILayout.BeginHorizontal();
            if (GUILayout.Button("Back"))
                review = false;
            if (GUILayout.Button(draftEnabled ? "Save and enable" : "Save with feeding off"))
                Save();
            GUILayout.EndHorizontal();
        }

        private void Save()
        {
            if (saveTask != null || !CanEdit() || !menuOpen())
                return;

            string value = string.Join("; ", routes.Select(route => route.Encode()));
            if ((draftEnabled || routes.Count > 0) && BulkFeedRoute.ParseList(value) == null)
            {
                status = "Choose two different rockets and a valid item filter for every route.";
                return;
            }
            if (!string.Equals(lastRoute, liveRoute.Value, StringComparison.Ordinal) || lastEnabled != liveEnabled.Value)
            {
                status = "The settings changed while editing. Close and reopen this editor.";
                return;
            }
            for (int i = 0; i < limits.Length; ++i)
            {
                var entry = limitEntries[i];
                if (!Equals(lastLimits[i], entry.BoxedValue))
                {
                    status = "The settings changed while editing. Close and reopen this editor.";
                    return;
                }
                if (entry is ConfigEntry<int>)
                {
                    if (!int.TryParse(limits[i], NumberStyles.None, CultureInfo.InvariantCulture, out int number))
                    {
                        status = $"{LimitLabels[i]} needs a whole number of zero or more.";
                        return;
                    }
                    nextLimits[i] = number;
                }
                else
                {
                    if (!float.TryParse(limits[i], NumberStyles.AllowDecimalPoint, CultureInfo.InvariantCulture,
                            out float number) || float.IsNaN(number) || float.IsInfinity(number) || number < 0)
                    {
                        status = $"{LimitLabels[i]} needs a number of zero or more.";
                        return;
                    }
                    nextLimits[i] = number;
                }
                var range = entry.Description.AcceptableValues;
                if (range != null && !range.IsValid(nextLimits[i]))
                {
                    status = $"{LimitLabels[i]} is outside the range in ModConfMenu.";
                    return;
                }
            }

            bool autoSave = config.SaveOnConfigSet;
            config.SaveOnConfigSet = false;
            try
            {
                liveEnabled.Value = false;
                liveRoute.Value = lastRoute = value;
                for (int i = 0; i < limits.Length; ++i)
                    limitEntries[i].BoxedValue = lastLimits[i] = nextLimits[i];
                liveEnabled.Value = lastEnabled = draftEnabled;
            }
            finally
            {
                config.SaveOnConfigSet = autoSave;
            }
            review = false;
            status = "Saving trade routes…";
            saveTask = Task.Run(() => config.Save());
        }

        private void Reject(string reason) => log.LogWarning($"Trade route editor rejected a request. events={++rejected} {reason}");

        private void Close()
        {
            if (shown)
                log.LogDebug($"Trade route editor closed. opened={opened} closed={++cancelled} saves={saved} errors={saveErrors}");
            shown = false;
            if (shield)
            {
                shield.SetActive(false);
                UnityEngine.Object.Destroy(shield);
            }
            root = shield = null;
        }

        public void Dispose() => Close();
    }
}
