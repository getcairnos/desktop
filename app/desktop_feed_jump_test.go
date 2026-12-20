package main

import "testing"

func TestBuildRouterJumpURL_PreservesSubTabForAllTabs(t *testing.T) {
	base := "http://192.168.101.1"
	cases := []struct {
		name string
		jt   DesktopJumpTarget
		want string
	}{
		{
			name: "SettingsSubTab",
			jt:   DesktopJumpTarget{Tab: "settings", SubTab: "general"},
			want: "http://192.168.101.1/#settings/general",
		},
		{
			name: "RemotePairingSubTab",
			jt:   DesktopJumpTarget{Tab: "remote", SubTab: "pairing"},
			want: "http://192.168.101.1/#remote/pairing",
		},
		{
			name: "AIServiceClientsSubTab",
			jt:   DesktopJumpTarget{Tab: "aiservice", SubTab: "clients"},
			want: "http://192.168.101.1/#aiservice/clients",
		},
		{
			name: "TabOnlyWithoutSub",
			jt:   DesktopJumpTarget{Tab: "routing"},
			want: "http://192.168.101.1/#routing",
		},
		{
			name: "EmptyDefaultsToOverview",
			jt:   DesktopJumpTarget{},
			want: "http://192.168.101.1/#overview",
		},
		{
			name: "WithSelectorUsesJumpRoute",
			jt:   DesktopJumpTarget{Tab: "remote", SubTab: "pairing", Selector: "#btnPair"},
			want: "http://192.168.101.1/#jump?selector=%23btnPair&sub=pairing&tab=remote",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := BuildRouterJumpURL(base, tc.jt)
			if got != tc.want {
				t.Fatalf("BuildRouterJumpURL(%+v) = %q, want %q", tc.jt, got, tc.want)
			}
		})
	}
}
