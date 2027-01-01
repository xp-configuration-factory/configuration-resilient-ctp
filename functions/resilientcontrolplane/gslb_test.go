package main

import "testing"

func TestReadGslbs(t *testing.T) {
	const host = "app.example.com"
	type obj = map[string]any
	gslbOf := func(health obj, records obj, exposed ...any) obj {
		return obj{"status": obj{"serviceHealth": health, "healthyRecords": records, "loadBalancer": obj{"exposedIps": exposed}}}
	}
	here, elsewhere := []any{"192.0.2.1", "192.0.2.2"}, []any{"198.51.100.1"}
	serving := gslbOf(obj{host: "Healthy"}, obj{host: here}, "192.0.2.2")
	other := gslbOf(obj{"other.example.com": "Unhealthy"}, obj{"other.example.com": here}, "192.0.2.2")

	cases := map[string]struct {
		gslbs []obj
		want  gslbSignal
	}{
		"None":               {nil, gslbSignal{healthy: true, active: true}},
		"Serving":            {[]obj{serving}, gslbSignal{found: true, healthy: true, active: true}},
		"ServedElsewhere":    {[]obj{gslbOf(obj{host: "Healthy"}, obj{host: elsewhere}, "192.0.2.2")}, gslbSignal{found: true, healthy: true}},
		"NotExposed":         {[]obj{gslbOf(obj{host: "Healthy"}, obj{host: here})}, gslbSignal{found: true, healthy: true}},
		"OneHostnameIll":     {[]obj{gslbOf(obj{host: "Healthy", "b": "NotFound"}, obj{host: here}, "192.0.2.1")}, gslbSignal{found: true, active: true}},
		"NothingReported":    {[]obj{{}}, gslbSignal{found: true}},
		"TheOneWithRecords":  {[]obj{other, serving}, gslbSignal{found: true, healthy: true, active: true}},
		"RecordsCanBeEmpty":  {[]obj{other, gslbOf(obj{host: "Healthy"}, obj{host: []any{}}, "192.0.2.1")}, gslbSignal{found: true, healthy: true}},
		"OtherwiseTheFirst":  {[]obj{other, {}}, gslbSignal{found: true}},
		"TheFirstOfSeveral":  {[]obj{serving, gslbOf(obj{host: "Unhealthy"}, obj{host: here}, "192.0.2.1")}, gslbSignal{found: true, healthy: true, active: true}},
		"RecordsOfNoAddress": {[]obj{gslbOf(obj{host: "Healthy"}, obj{host: nil}, "192.0.2.1")}, gslbSignal{found: true, healthy: true}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := readGslbs(tc.gslbs, host); got != tc.want {
				t.Errorf("want %+v, got %+v", tc.want, got)
			}
		})
	}
}
