package diff

import (
	"errors"
	"fmt"

	"github.com/argoproj/argo-cd/gitops-engine/v3/pkg/diff"
	"k8s.io/apimachinery/pkg/apis/meta/v1/unstructured"

	"github.com/argoproj/argo-cd/v3/pkg/apis/application/v1alpha1"
	"github.com/argoproj/argo-cd/v3/util/argo/normalizers"
)

// JQTimeoutSideError reports which side(s) of the normalization timed out on a JQ ignore rule.
type JQTimeoutSideError struct {
	Live      bool
	Generated bool
	Err       error
}

func (e *JQTimeoutSideError) Error() string {
	switch {
	case e.Live && e.Generated:
		return fmt.Sprintf("JQ normalization timed out on both live and generated sides: %v", e.Err)
	case e.Live:
		return fmt.Sprintf("JQ normalization timed out on the live side: %v", e.Err)
	default:
		return fmt.Sprintf("JQ normalization timed out on the generated side: %v", e.Err)
	}
}

func (e *JQTimeoutSideError) Unwrap() error {
	return e.Err
}

// Normalize applies the full normalization on the lives and configs resources based
// on the provided DiffConfig. When FailOnJQTimeout is enabled, both sides are normalized
// even if the first one times out so the returned JQTimeoutSideError reports the side(s)
// that timed out.
func Normalize(lives, configs []*unstructured.Unstructured, diffConfig DiffConfig) (*NormalizationResult, error) {
	// Extract annotation-based ignores from configs BEFORE normalization
	mergedIgnores := resolvedIgnores(configs, diffConfig.Ignores())

	result, err := preDiffNormalize(lives, configs, diffConfig)
	if err != nil {
		return nil, err
	}
	diffNormalizer, err := newDiffNormalizer(mergedIgnores, diffConfig.Overrides(), diffConfig.IgnoreNormalizerOpts())
	if err != nil {
		return nil, err
	}

	// Normalize both sides even if the first one times out, so a caller can tell a
	// live-only, generated-only, or both-sides timeout apart.
	var liveErr, generatedErr error
	for _, live := range result.Lives {
		if live != nil {
			if err := diffNormalizer.Normalize(live); err != nil {
				liveErr = err
				break
			}
		}
	}
	for _, target := range result.Targets {
		if target != nil {
			if err := diffNormalizer.Normalize(target); err != nil {
				generatedErr = err
				break
			}
		}
	}
	if errors.Is(liveErr, normalizers.ErrJQExecutionTimeout) || errors.Is(generatedErr, normalizers.ErrJQExecutionTimeout) {
		return nil, &JQTimeoutSideError{
			Live:      errors.Is(liveErr, normalizers.ErrJQExecutionTimeout),
			Generated: errors.Is(generatedErr, normalizers.ErrJQExecutionTimeout),
			Err:       errors.Join(liveErr, generatedErr),
		}
	}
	if liveErr != nil {
		return nil, liveErr
	}
	if generatedErr != nil {
		return nil, generatedErr
	}
	return result, nil
}

// newDiffNormalizer creates normalizer that uses Argo CD and application settings to normalize the resource prior to diffing.
func newDiffNormalizer(ignore []v1alpha1.ResourceIgnoreDifferences, overrides map[string]v1alpha1.ResourceOverride, opts normalizers.IgnoreNormalizerOpts) (diff.Normalizer, error) {
	ignoreNormalizer, err := normalizers.NewIgnoreNormalizer(ignore, overrides, opts)
	if err != nil {
		return nil, err
	}
	knownTypesNorm, err := normalizers.NewKnownTypesNormalizer(overrides)
	if err != nil {
		return nil, err
	}

	return &composableNormalizer{normalizers: []diff.Normalizer{ignoreNormalizer, knownTypesNorm}}, nil
}

type composableNormalizer struct {
	normalizers []diff.Normalizer
}

// Normalize performs resource normalization.
func (n *composableNormalizer) Normalize(un *unstructured.Unstructured) error {
	for i := range n.normalizers {
		if err := n.normalizers[i].Normalize(un); err != nil {
			return err
		}
	}
	return nil
}
