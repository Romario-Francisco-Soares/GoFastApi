package observability

import "fmt"

// Merge agrega as métricas de other neste registro. Contadores e gauges são
// somados; histogramas somam count, sum e os buckets correspondentes. O merge é
// usado para consolidar métricas de múltiplos workers/réplicas em um único
// endpoint Prometheus.
//
// Famílias com o mesmo nome precisam ter o mesmo tipo e, no caso de
// histogramas, os mesmos limites de bucket. Caso contrário Merge retorna erro
// sem alterar o registro.
func (r *Registry) Merge(other *Registry) error {
	if r == nil || other == nil || r == other {
		return nil
	}

	other.mu.RLock()
	names := append([]string(nil), other.order...)
	families := make(map[string]*family, len(other.families))
	for name, source := range other.families {
		families[name] = source
	}
	other.mu.RUnlock()

	for _, name := range names {
		source := families[name]
		if source == nil {
			continue
		}
		if err := r.mergeFamily(name, source); err != nil {
			return err
		}
	}
	return nil
}

// MergeRegistries cria um novo registro com a soma de todos os registros
// informados. Registros nil são ignorados.
func MergeRegistries(registries ...*Registry) (*Registry, error) {
	merged := NewRegistry()
	for _, registry := range registries {
		if registry == nil {
			continue
		}
		if err := merged.Merge(registry); err != nil {
			return nil, err
		}
	}
	return merged, nil
}

func (r *Registry) mergeFamily(name string, source *family) error {
	source.mu.RLock()
	keys := append([]string(nil), source.order...)
	sourceSeries := make([]*series, 0, len(keys))
	for _, key := range keys {
		if item := source.series[key]; item != nil {
			sourceSeries = append(sourceSeries, item)
		}
	}
	source.mu.RUnlock()

	r.mu.RLock()
	target := r.families[name]
	r.mu.RUnlock()
	if target == nil {
		target = r.family(name, source.help, source.kind, source.buckets)
	} else {
		if target.kind != source.kind {
			return fmt.Errorf("observability: cannot merge metric %q: kind %s does not match %s", name, source.kind, target.kind)
		}
		if target.kind == kindHistogram && !equalBuckets(target.buckets, source.buckets) {
			return fmt.Errorf("observability: cannot merge histogram %q: buckets differ", name)
		}
	}

	for _, item := range sourceSeries {
		if source.kind == kindHistogram {
			item.mu.Lock()
			count, sum := item.count, item.sum
			buckets := append([]int64(nil), item.buckets...)
			item.mu.Unlock()

			merged := target.get(item.labels)
			merged.mu.Lock()
			merged.count += count
			merged.sum += sum
			for index, value := range buckets {
				if index < len(merged.buckets) {
					merged.buckets[index] += value
				}
			}
			merged.mu.Unlock()
			continue
		}
		target.get(item.labels).add(item.load())
	}
	return nil
}

func equalBuckets(left, right []float64) bool {
	if len(left) != len(right) {
		return false
	}
	for index := range left {
		if left[index] != right[index] {
			return false
		}
	}
	return true
}
