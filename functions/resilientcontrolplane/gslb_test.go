package main

import "testing"

func TestReadGslbs(t *testing.T) {
	const host = "app.example.com"
	type obj = map[string]any
	gslbOf := func(health obj, records obj, exposed ...any) obj {
		return obj{"status": obj{"serviceHealth": health, "healthyRecords": records, "loadBalancer": obj{"exposedIps": exposed}}}
	}
	// specFor is a Gslb on which k8gb has reported nothing yet.
	specFor := func(hosts ...string) obj {
		var rules []any
		for _, h := range hosts {
			rules = append(rules, obj{"host": h})
		}
		return obj{"spec": obj{"ingress": obj{"rules": rules}}}
	}
	here, elsewhere := []any{"192.0.2.1", "192.0.2.2"}, []any{"198.51.100.1"}
	serving := gslbOf(obj{host: "Healthy"}, obj{host: here}, "192.0.2.2")
	ill := gslbOf(obj{host: "Unhealthy"}, obj{host: here}, "192.0.2.1")
	other := gslbOf(obj{"other.example.com": "Unhealthy"}, obj{"other.example.com": here}, "192.0.2.2")
	none := gslbSignal{healthy: true, active: true}

	cases := map[string]struct {
		own    obj
		others []obj
		want   gslbSignal
	}{
		"None":               {nil, nil, none},
		"Serving":            {nil, []obj{serving}, gslbSignal{found: true, healthy: true, active: true}},
		"ServedElsewhere":    {nil, []obj{gslbOf(obj{host: "Healthy"}, obj{host: elsewhere}, "192.0.2.2")}, gslbSignal{found: true, healthy: true}},
		"NotExposed":         {nil, []obj{gslbOf(obj{host: "Healthy"}, obj{host: here})}, gslbSignal{found: true, healthy: true}},
		"OneHostnameIll":     {nil, []obj{gslbOf(obj{host: "Healthy", "b": "NotFound"}, obj{host: here}, "192.0.2.1")}, gslbSignal{found: true, active: true}},
		"RecordsCanBeEmpty":  {nil, []obj{other, gslbOf(obj{host: "Healthy"}, obj{host: []any{}}, "192.0.2.1")}, gslbSignal{found: true, healthy: true}},
		"RecordsOfNoAddress": {nil, []obj{gslbOf(obj{host: "Healthy"}, obj{host: nil}, "192.0.2.1")}, gslbSignal{found: true, healthy: true}},

		// Which one counts
		"ByItsSpec":         {nil, []obj{other, specFor("other.example.com", host)}, gslbSignal{found: true}},
		"ByItsHealth":       {nil, []obj{other, gslbOf(obj{host: "Healthy"}, nil)}, gslbSignal{found: true, healthy: true}},
		"ByItsRecords":      {nil, []obj{other, gslbOf(nil, obj{host: here}, "192.0.2.1")}, gslbSignal{found: true, active: true}},
		"TheFirstOfSeveral": {nil, []obj{serving, ill}, gslbSignal{found: true, healthy: true, active: true}},
		"OnlyOthers":        {nil, []obj{other, specFor("other.example.com"), {}}, none},
		"OwnFirst":          {ill, []obj{serving}, gslbSignal{found: true, active: true}},
		"OwnIsNew":          {obj{}, nil, gslbSignal{found: true}},
		// It is healthy, but that is about the hostname before.
		"OwnOfTheHostnameBefore": {
			gslbOf(obj{"other.example.com": "Healthy"}, obj{"other.example.com": here}, "192.0.2.2"), nil,
			gslbSignal{found: true, healthy: true},
		},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := readGslbs(tc.own, tc.others, host); got != tc.want {
				t.Errorf("want %+v, got %+v", tc.want, got)
			}
		})
	}
}
