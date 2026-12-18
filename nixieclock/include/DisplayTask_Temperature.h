#pragma once

#include "DisplayTask.h"

class DisplayTask_Temperature : public DisplayTask {
public:
	DisplayTask_Temperature();

	bool refresh() override;

protected:
	bool isActive() const override;
};
