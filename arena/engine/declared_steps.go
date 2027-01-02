package engine

import (
	"github.com/AltairaLabs/PromptKit/runtime/v2/pipeline/stage"

	"github.com/AltairaLabs/promptarena/v2/arena/assertions/compositionteam"
)

// declaredSteps adds the steps that the run's compositions declare to what its
// recorder saw of them, so that a check can tell a step that did not run from one
// that does not exist.
type declaredSteps struct {
	*stage.CompositionRecorder
	ids []string
}

// CompositionMetadata implements CompositionMetadataProvider.
func (d *declaredSteps) CompositionMetadata() map[string]any {
	metadata := d.CompositionRecorder.CompositionMetadata()
	metadata[compositionteam.DeclaredStepsKey] = d.ids
	return metadata
}
